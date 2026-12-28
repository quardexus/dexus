// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package api implements the Dexus HTTP gateway: info/modules/p2p routes and
// the reverse-proxy fallback that forwards /v1/{module}/... to running modules.
package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/mattn/go-isatty"
	"github.com/quardexus/dexus/internal/authtoken"
	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/consoleout"
	"github.com/quardexus/dexus/internal/modules"
	"github.com/quardexus/dexus/internal/p2p"
	"github.com/quardexus/dexus/internal/proxy"
	"github.com/quardexus/dexus/internal/version"
	"github.com/quardexus/dexus/plexus"
)

type Server struct {
	config        *config.Config
	router        *gin.Engine
	moduleManager *modules.Manager
	proxy         *proxy.Proxy
	p2pMu         sync.Mutex
	p2pConfig     p2p.NodeConfig
	p2pNode       *p2p.Node
	p2pClosed     bool
	plexus        atomic.Pointer[plexus.Node]
	plexusHTTP    atomic.Bool
	console       *consoleout.Output
}

// p2pCloseTimeout bounds the wait for peers that do not answer a close.
const p2pCloseTimeout = 5 * time.Second

type InfoResponse struct {
	Name      string     `json:"name"`
	Version   string     `json:"version"`
	Status    string     `json:"status"`
	Timestamp time.Time  `json:"timestamp"`
	System    SystemInfo `json:"system"`
}

type SystemInfo struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	GoVersion    string `json:"go_version"`
	Port         int    `json:"port"`
	ModuleCount  int    `json:"module_count"`
}

type ModuleResponse struct {
	Name       string                 `json:"name"`
	Status     string                 `json:"status"`
	Port       int                    `json:"port,omitempty"`
	PID        int                    `json:"pid,omitempty"`
	StartTime  *time.Time             `json:"start_time,omitempty"`
	LastError  string                 `json:"last_error,omitempty"`
	Parameters map[string]interface{} `json:"parameters,omitempty"`
}

type AutostartRequest struct {
	Autostart bool `json:"autostart"`
}

func NewServer(cfg *config.Config) *Server {
	gin.SetMode(gin.ReleaseMode)

	moduleManager := modules.NewManager(cfg)
	proxyHandler := proxy.NewProxy(moduleManager)
	proxyHandler.SetAdminToken(cfg.Server.AdminToken)

	router := gin.New()
	_ = router.SetTrustedProxies(nil) // or a client could name any address as its own
	console := new(consoleout.Output)
	router.Use(accessLog(console))
	router.Use(recoverPanics(console))
	loopbackOnly := cfg.Server.IsLoopback()
	router.Use(adminAuth(cfg.Server.AdminToken, !loopbackOnly, loopbackOnly))

	// Setup P2P Node
	p2pDataDir := strings.TrimSpace(cfg.Server.P2PDataDir)
	if p2pDataDir == "" {
		p2pDataDir = "dexus-data/p2p"
	}
	p2pCfg := p2p.NodeConfig{
		DataDir:      p2pDataDir,
		Name:         "dexus-node",
		DexusVersion: version.GetVersion(),
		ListenURLs:   []string{fmt.Sprintf("http://localhost:%d", cfg.Server.Port)},
	}
	server := &Server{
		config:        cfg,
		router:        router,
		moduleManager: moduleManager,
		proxy:         proxyHandler,
		p2pConfig:     p2pCfg,
		console:       console,
	}

	server.setupRoutes()

	return server
}

// accessLog is gin.Logger for a console that can block: no request waits for it.
func accessLog(console *consoleout.Output) gin.HandlerFunc {
	out, colored := gin.DefaultWriter, false
	if file, ok := out.(*os.File); ok && os.Getenv("TERM") != "dumb" {
		colored = isatty.IsTerminal(file.Fd()) || isatty.IsCygwinTerminal(file.Fd())
	}
	return gin.LoggerWithConfig(gin.LoggerConfig{Output: console.To(out), Formatter: func(p gin.LogFormatterParams) string {
		return accessLogLine(p, colored || p.IsOutputColor())
	}})
}

// MuteConsole keeps the access log and the reports of panics off a screen that
// a terminal interface owns.
func (s *Server) MuteConsole(muted bool) { s.console.Mute(muted) }

// accessLogLine is gin's own format, which gin colors only when it writes to the
// terminal itself. The query is left out: it can carry the credential of a module.
func accessLogLine(p gin.LogFormatterParams, colored bool) string {
	var status, method, reset string
	if colored {
		status, method, reset = p.StatusCodeColor(), p.MethodColor(), p.ResetColor()
	}
	if p.Latency > time.Minute {
		p.Latency = p.Latency.Truncate(time.Second)
	}
	p.Path, _, _ = strings.Cut(p.Path, "?")
	return fmt.Sprintf("[GIN] %v |%s %3d %s| %13v | %15s |%s %-7s %s %#v\n%s",
		p.TimeStamp.Format("2006/01/02 - 15:04:05"), status, p.StatusCode, reset,
		p.Latency, p.ClientIP, method, p.Method, reset, p.Path, p.ErrorMessage)
}

// recoverPanics leaves http.ErrAbortHandler to net/http, which then breaks the
// client's connection: every live stream that a browser closes ends like that.
func recoverPanics(console *consoleout.Output) gin.HandlerFunc {
	out := console.To(gin.DefaultErrorWriter)
	return func(c *gin.Context) {
		defer func() {
			err := recover()
			if err == nil {
				return
			}
			if err == http.ErrAbortHandler {
				panic(err)
			}
			fmt.Fprintf(out, "[GIN] %s panic: %v\n%s\n", time.Now().Format("2006/01/02 - 15:04:05"), err, debug.Stack())
			c.AbortWithStatus(http.StatusInternalServerError)
		}()
		c.Next()
	}
}

func (s *Server) ensureP2PNode() (*p2p.Node, error) {
	s.p2pMu.Lock()
	defer s.p2pMu.Unlock()
	if s.p2pClosed {
		return nil, errors.New("P2P is shut down")
	}
	if s.p2pNode != nil {
		return s.p2pNode, nil
	}
	node, err := p2p.NewNode(s.p2pConfig)
	if err != nil {
		return nil, err
	}
	s.p2pNode = node
	return node, nil
}

// StartAutoStart launches modules with autostart=true in the background.
func (s *Server) StartAutoStart() {
	go s.moduleManager.StartAutoStartModules()
}

// GetManager exposes the module manager for external consumers (e.g. TUI).
func (s *Server) GetManager() *modules.Manager {
	return s.moduleManager
}

func (s *Server) setupRoutes() {
	v1 := s.router.Group("/v1")
	{
		v1.GET("/info", s.handleInfo)
		v1.GET("/modules", s.handleListModules)
		v1.POST("/modules/:name/start", s.handleStartModule)
		v1.POST("/modules/:name/stop", s.handleStopModule)
		v1.PUT("/modules/:name/autostart", s.handleModuleAutostart)

		p2pGrp := v1.Group("/p2p")
		{
			p2pGrp.GET("/ws", s.handleP2PWS)
			p2pGrp.GET("/status", s.handleP2PStatus)
			p2pGrp.GET("/blobs/:sha256", s.handleP2PBlob)
		}
		v1.Any("/plexus/*path", s.handlePlexus)
	}
	s.router.GET("/health", s.handleHealth)
	s.router.NoRoute(gin.WrapH(s.proxy))
}

// adminAuth guards the engine's own control plane. Everything else the router
// serves stays out of scope on purpose:
//   - /v1/{module}/... is reverse-proxied application traffic. Modules
//     authenticate their own APIs, and requiring the gateway token here would
//     reject every write an installed app makes through the gateway.
//   - /v1/p2p/ws and /v1/p2p/blobs/... face remote peers, which cannot hold a
//     local token; those channels authenticate with signed envelopes instead.
//
// protectReads additionally requires the token for control-plane reads. They
// stay readable without it on loopback, where no cross-origin page can read the
// response anyway (the control plane sends no CORS headers).
func adminAuth(token string, protectReads bool, loopbackOnly bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Refused before the token question, and regardless of whether a token
		// is configured: a page in the operator's browser can reach a loopback
		// port, and multipart/form-data needs no preflight, so without this a
		// visited web page could drive the control plane blind. Tools are
		// unaffected — curl and the shell send neither header.
		if adminControlRoute(c.Request.URL.Path) && !mutationFromBrowserAllowed(c.Request, loopbackOnly) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "cross-document requests may not change engine state",
			})
			return
		}
		// A page can have its name changed to a local address after it loaded (DNS
		// rebinding). For the browser this engine is then the page's own origin, and
		// only the name still tells them apart.
		if adminControlRoute(c.Request.URL.Path) && fromBrowser(c.Request) && !directHost(c.Request.Host) &&
			(token == "" || !authtoken.InHeader(c.GetHeader("Authorization"), token)) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "open the control plane by its address or as localhost, or send the admin token",
			})
			return
		}
		// An admin token is optional. Preserve the established local/API behavior
		// when the operator has not configured one; setting DEXUS_ADMIN_TOKEN
		// explicitly enables the gate below.
		if token == "" {
			c.Next()
			return
		}
		if !adminControlRoute(c.Request.URL.Path) || c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		if !protectReads && (c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead) {
			c.Next()
			return
		}
		if !authtoken.InHeader(c.GetHeader("Authorization"), token) {
			c.Header("WWW-Authenticate", "Bearer")
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "admin authentication required"})
			return
		}
		c.Next()
	}
}

// mutationFromBrowserAllowed reports whether a state-changing control request
// may proceed given where the browser says it came from.
//
// Reads are always allowed; only methods that change engine state are judged.
// Sec-Fetch-Site is set by the browser and cannot be forged by page script, so
// it decides when present: same-origin and none (address bar, a tool) pass on a
// valid host, while cross-site AND same-site are refused — loopback ports share
// a site, so a page on another local port is same-site, not cross-site. When
// Sec-Fetch-Site is absent, non-browser tools pass unless they carry a foreign
// Origin, while browser-looking requests must present a same-origin Origin or
// Referer on a valid host.
func mutationFromBrowserAllowed(r *http.Request, loopbackOnly bool) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
	case "same-origin", "none":
		return !loopbackOnly || loopbackRequestHost(r.Host)
	case "same-site", "cross-site":
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" {
		if loopbackOnly && !loopbackRequestHost(r.Host) {
			return false
		}
		return originMatchesRequest(origin, r)
	}
	if requestLooksLikeBrowser(r) {
		if loopbackOnly && !loopbackRequestHost(r.Host) {
			return false
		}
		referer := strings.TrimSpace(r.Header.Get("Referer"))
		return referer != "" && refererOriginMatchesRequest(referer, r)
	}
	return true
}

func fromBrowser(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Site") != "" || r.Header.Get("Origin") != "" || requestLooksLikeBrowser(r)
}

func requestLooksLikeBrowser(r *http.Request) bool {
	if r.Header.Get("Referer") != "" || r.Header.Get("Sec-Fetch-Mode") != "" || r.Header.Get("Sec-Fetch-Dest") != "" {
		return true
	}
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	return strings.Contains(ua, "mozilla/") || strings.Contains(ua, "applewebkit/") || strings.Contains(ua, "gecko/") || strings.Contains(ua, "chrome/") || strings.Contains(ua, "safari/")
}

func expectedRequestScheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func originMatchesRequest(origin string, r *http.Request) bool {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if !strings.EqualFold(parsed.Scheme, expectedRequestScheme(r)) {
		return false
	}
	return strings.EqualFold(parsed.Host, r.Host)
}

func refererOriginMatchesRequest(referer string, r *http.Request) bool {
	parsed, err := url.Parse(referer)
	if err != nil || parsed.User != nil || parsed.Host == "" {
		return false
	}
	if !strings.EqualFold(parsed.Scheme, expectedRequestScheme(r)) {
		return false
	}
	return strings.EqualFold(parsed.Host, r.Host)
}

// loopbackRequestHost rejects a browser-controlled Host value that reached a
// loopback listener through DNS rebinding. Command-line clients without browser
// provenance headers keep their established behavior in the caller above.
func loopbackRequestHost(hostPort string) bool {
	host := requestHostName(hostPort)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// directHost reports whether a request names this computer in a way that no
// other site can take over: by an address, as localhost or by its own name.
func directHost(hostPort string) bool {
	host := requestHostName(hostPort)
	own, _ := os.Hostname()
	return net.ParseIP(host) != nil || strings.EqualFold(host, "localhost") || own != "" && strings.EqualFold(host, own)
}

func requestHostName(hostPort string) string {
	host := hostPort
	if splitHost, _, err := net.SplitHostPort(hostPort); err == nil {
		host = splitHost
	}
	return strings.TrimSuffix(strings.Trim(host, "[]"), ".")
}

// adminControlRoute reports whether path is served by the engine itself rather
// than forwarded to a module.
func adminControlRoute(path string) bool {
	return path == "/v1/info" || path == "/v1/modules" || path == "/v1/p2p/status" ||
		strings.HasPrefix(path, "/v1/modules/") || strings.HasPrefix(path, "/v1/plexus/")
}

func (s *Server) handlePlexus(c *gin.Context) {
	node := s.plexus.Load()
	if node == nil || !s.plexusHTTP.Load() {
		c.JSON(http.StatusNotFound, gin.H{"error": "plexus is off on this device"})
		return
	}
	http.StripPrefix("/v1/plexus", node.Handler()).ServeHTTP(c.Writer, c.Request)
}

func (s *Server) handleInfo(c *gin.Context) {
	modules := s.moduleManager.ListModules()

	response := InfoResponse{
		Name:      "Dexus",
		Version:   version.GetVersion(),
		Status:    "running",
		Timestamp: time.Now(),
		System: SystemInfo{
			OS:           runtime.GOOS,
			Architecture: runtime.GOARCH,
			GoVersion:    runtime.Version(),
			Port:         s.config.Server.Port,
			ModuleCount:  len(modules),
		},
	}

	c.JSON(http.StatusOK, response)
}

func (s *Server) handleListModules(c *gin.Context) {
	modules := s.moduleManager.ListModules()
	configModules := s.config.SnapshotModules()

	result := make(map[string]ModuleResponse)

	for _, configModule := range configModules {
		moduleResp := ModuleResponse{
			Name:       configModule.Name,
			Status:     "stopped",
			Parameters: configModule.Parameters,
		}

		if instance, exists := modules[configModule.Name]; exists {
			moduleResp.Status = string(instance.Status)
			moduleResp.Port = instance.Port
			moduleResp.PID = instance.PID
			if !instance.StartTime.IsZero() {
				moduleResp.StartTime = &instance.StartTime
			}
			moduleResp.LastError = instance.LastError
		}

		result[configModule.Name] = moduleResp
	}

	c.JSON(http.StatusOK, result)
}

func (s *Server) handleStartModule(c *gin.Context) {
	name := c.Param("name")

	// Handle the optional ?autostart=true|false query parameter.
	if val := c.Query("autostart"); val != "" {
		flag, err := strconv.ParseBool(val)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid autostart value"})
			return
		}
		if err := s.config.UpdateModuleAutostart(name, flag); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	}

	if err := s.moduleManager.StartModule(name); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": fmt.Sprintf("Module %s start initiated", name)})
}

func (s *Server) handleStopModule(c *gin.Context) {
	name := c.Param("name")

	if err := s.moduleManager.StopModule(name); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": fmt.Sprintf("Module %s stopped", name)})
}

func (s *Server) handleModuleAutostart(c *gin.Context) {
	name := c.Param("name")

	var req AutostartRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request format"})
		return
	}

	if err := s.config.UpdateModuleAutostart(name, req.Autostart); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": fmt.Sprintf("Module %s autostart set to %v", name, req.Autostart),
	})
}

func (s *Server) handleHealth(c *gin.Context) {
	moduleMap := s.moduleManager.ListModules()
	runningCount := 0

	for _, instance := range moduleMap {
		if instance.Status == modules.StatusRunning {
			runningCount++
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"status":          "healthy",
		"timestamp":       time.Now(),
		"modules_total":   s.config.ModuleCount(),
		"modules_running": runningCount,
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.router.ServeHTTP(w, r)
}

// Shutdown closes Plexus, stops all modules and meanwhile closes the P2P connections.
func (s *Server) Shutdown() {
	peersClosed := make(chan struct{})
	go func() {
		defer close(peersClosed)
		s.closeP2P()
	}()
	timeout := time.After(p2pCloseTimeout)
	s.ClosePlexus()
	s.moduleManager.Shutdown()
	select {
	case <-peersClosed:
	case <-timeout:
	}
}

func (s *Server) closeP2P() {
	s.p2pMu.Lock()
	s.p2pClosed = true
	node := s.p2pNode
	s.p2pMu.Unlock()
	if node != nil {
		node.Close()
	}
}

// ClosePlexus stops the peer-to-peer node.
func (s *Server) ClosePlexus() {
	if node := s.plexus.Swap(nil); node != nil {
		node.Close()
	}
}

// SetPlexus hands the peer-to-peer node to the server, which closes it before
// the modules: other devices must not act on a server that is going down.
// manage opens its management interface at /v1/plexus; an embedding
// application serves it behind its own checks instead.
func (s *Server) SetPlexus(node *plexus.Node, manage bool) {
	s.plexusHTTP.Store(manage)
	s.plexus.Store(node)
}

// Plexus returns the running peer-to-peer node, or nil.
func (s *Server) Plexus() *plexus.Node { return s.plexus.Load() }

func (s *Server) handleP2PStatus(c *gin.Context) {
	node, err := s.ensureP2PNode()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "P2P initialization failed"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"node_id":    node.ID(),
		"session_id": node.SessionID(),
		"peers":      node.Peers(),
	})
}

func (s *Server) handleP2PBlob(c *gin.Context) {
	node, err := s.ensureP2PNode()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "P2P initialization failed"})
		return
	}
	sha := c.Param("sha256")
	node.BlobStore().ServeBlob(c.Writer, c.Request, sha)
}

func (s *Server) handleP2PWS(c *gin.Context) {
	node, nodeErr := s.ensureP2PNode()
	if nodeErr != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "P2P initialization failed"})
		return
	}

	transport := p2p.NewWebSocketTransport()
	conn, err := transport.Accept(c.Writer, c.Request)
	if err != nil {
		// Accept() already writes HTTP error status if needed
		return
	}

	// Send our Hello right away
	helloEnv, err := node.HelloEnvelope("*")
	if err == nil {
		_ = conn.Send(c.Request.Context(), *helloEnv)
	}

	// The first inbound message authenticates and binds this connection. No
	// peer is visible and no other channel is routed before a signed hello.
	helloCtx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	first, err := conn.Receive(helloCtx)
	cancel()
	if err != nil || first.Type != p2p.TypeHello || first.Channel != p2p.ChannelControl ||
		p2p.VerifyEnvelope(first, time.Now()) != nil {
		_ = conn.Close()
		return
	}
	var hello p2p.HelloPayload
	if first.DecodePayload(&hello) != nil || hello.Protocol != p2p.ProtocolName ||
		hello.ProtocolVersion != p2p.ProtocolVersion || hello.NodeID != first.From ||
		hello.PublicKey != first.Pubkey || hello.SessionID == "" {
		_ = conn.Close()
		return
	}
	peer := p2p.NewPeer(p2p.PeerInfo{
		NodeID: hello.NodeID, SessionID: hello.SessionID, Name: hello.Name,
		ListenURLs: append([]string(nil), hello.ListenURLs...),
		Channels:   append([]string(nil), hello.Channels...),
		Features:   append([]string(nil), hello.Features...),
		Connected:  true, RemoteAddr: c.Request.RemoteAddr, Transport: "websocket",
	}, conn)
	if !node.AddPeer(peer) {
		return
	}
	defer node.RemovePeer(peer)

	for {
		env, err := conn.Receive(c.Request.Context())
		if err != nil || env.From != hello.NodeID || env.Pubkey != hello.PublicKey ||
			p2p.VerifyEnvelope(env, time.Now()) != nil {
			return
		}
		peer.Touch()
		node.HandleEnvelope(env)
	}
}
