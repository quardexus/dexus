// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

// Package proxy reverse-proxies /v1/{module}/... requests to the matching
// running module's local port.
package proxy

import (
	"crypto/subtle"
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"

	"github.com/quardexus/dexus/internal/modules"
)

// controlNamespace is the module path prefix reserved for the engine-to-module
// control channel (currently the /_dexus/init handshake). Modules serve it
// unauthenticated because only the engine is meant to reach it, over the
// module's loopback port.
const controlNamespace = "_dexus"

// moduleLocator is the slice of the module manager the proxy needs, so routing
// can be tested without launching real module processes.
type moduleLocator interface {
	GetModuleStatus(name string) (*modules.ModuleSnapshot, error)
}

// Proxy reverse-proxies versioned module requests (/v1/{module}/...) to the
// local port of the corresponding running module.
type Proxy struct {
	moduleManager moduleLocator
	adminToken    string
}

// NewProxy creates a Proxy backed by the given module manager.
func NewProxy(moduleManager *modules.Manager) *Proxy {
	return &Proxy{
		moduleManager: moduleManager,
	}
}

// SetAdminToken configures the engine admin token so the reverse proxy never
// forwards that standing host secret upstream to untrusted modules.
func (p *Proxy) SetAdminToken(token string) {
	p.adminToken = strings.TrimSpace(token)
}

// ServeHTTP routes /v1/{module}/{rest...} to the module's local reverse proxy,
// stripping the /v1/{module} prefix before forwarding.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")

	if path == "" {
		p.handleRoot(w, r)
		return
	}

	pathParts := strings.Split(path, "/")
	if len(pathParts) < 2 {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	version := pathParts[0]
	moduleName := pathParts[1]

	if version != "v1" {
		http.Error(w, "Unsupported API version", http.StatusNotFound)
		return
	}

	if moduleName == "dexus" {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	// The engine reaches the control channel directly on the module's loopback
	// port, so nothing legitimate arrives here. Answering 404 before the module
	// lookup keeps the response identical to any other unrouted path.
	if isControlPath(pathParts[2:]) {
		log.Printf("[WARNING] Rejected proxied control-channel request: %s %s", r.Method, r.URL.Path)
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}

	instance, err := p.moduleManager.GetModuleStatus(moduleName)
	if err != nil {
		http.Error(w, fmt.Sprintf("Module %s not found", moduleName), http.StatusNotFound)
		return
	}

	if instance.Status != modules.StatusRunning {
		http.Error(w, fmt.Sprintf("Module %s is not running (status: %s)", moduleName, instance.Status), http.StatusServiceUnavailable)
		return
	}

	targetURL := fmt.Sprintf("http://127.0.0.1:%d", instance.Port)
	target, err := url.Parse(targetURL)
	if err != nil {
		log.Printf("[ERROR] Failed to parse target URL %s: %v", targetURL, err)
		http.Error(w, "Internal server error", http.StatusInternalServerError)
		return
	}

	proxy := httputil.NewSingleHostReverseProxy(target)

	proxy.ModifyResponse = func(resp *http.Response) error {
		resp.Header.Set("X-Dexus-Module", moduleName)
		resp.Header.Set("X-Dexus-Version", version)
		resp.Header.Set("X-Multidex-Embedded", "1")
		return nil
	}

	proxy.ErrorHandler = func(_ http.ResponseWriter, _ *http.Request, err error) {
		// Headers may already be sent (the proxy can fail mid-body), so calling
		// http.Error here could corrupt the response. Log and let net/http close
		// the connection, which surfaces as http.ErrAbortHandler.
		log.Printf("[ERROR] Proxy error for module %s: %v", moduleName, err)
	}

	upstream := r.Clone(r.Context())
	upstream.Header = r.Header.Clone()
	if p.matchesAdminAuthorization(upstream.Header.Get("Authorization")) {
		upstream.Header.Del("Authorization")
	}
	upstream.URL.Path = "/" + strings.Join(pathParts[2:], "/")
	upstream.URL.RawPath = ""
	proxy.ServeHTTP(w, upstream)
}

func (p *Proxy) matchesAdminAuthorization(header string) bool {
	if p.adminToken == "" {
		return false
	}
	const prefix = "Bearer "
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	provided := strings.TrimSpace(strings.TrimPrefix(header, prefix))
	return len(provided) == len(p.adminToken) && subtle.ConstantTimeCompare([]byte(provided), []byte(p.adminToken)) == 1
}

// isControlPath reports whether the module-relative segments address the
// reserved control namespace. Backslashes and slashes are normalized and the
// path is cleaned first so "a/../_dexus" or "\_dexus" cannot slip through;
// comparison is case-insensitive because module routers disagree.
func isControlPath(segments []string) bool {
	joined := strings.ReplaceAll(strings.Join(segments, "/"), "\\", "/")
	first := strings.TrimPrefix(path.Clean("/"+joined), "/")
	if i := strings.IndexByte(first, '/'); i >= 0 {
		first = first[:i]
	}
	return strings.EqualFold(first, controlNamespace)
}

// handleRoot serves a plain-text liveness banner for the proxy root path.
func (p *Proxy) handleRoot(w http.ResponseWriter, r *http.Request) {
	body := "Dexus is running\n\n\nDeveloped by Quardexus"

	w.Header().Set("Content-Type", "text/plain")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(body)); err != nil {
		log.Printf("[ERROR] Failed to write response to client: %v", err)
	}
}
