// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package proxy

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/quardexus/dexus/internal/modules"
)

// fakeLocator reports a single module as running on port.
type fakeLocator struct {
	name   string
	port   int
	status modules.ModuleStatus
}

func (f fakeLocator) GetModuleStatus(name string) (*modules.ModuleSnapshot, error) {
	if name != f.name {
		return nil, fmt.Errorf("module %s not found", name)
	}
	status := f.status
	if status == "" {
		status = modules.StatusRunning
	}
	return &modules.ModuleSnapshot{Name: name, Status: status, Port: f.port}, nil
}

func TestStartingModuleIsNotProxied(t *testing.T) {
	module, seen := startModule(t)
	proxy := &Proxy{moduleManager: fakeLocator{name: "demo", port: modulePort(t, module), status: modules.StatusStarting}}
	w := httptest.NewRecorder()
	proxy.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/demo/api/data", nil))
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "starting") {
		t.Fatalf("starting module response: %d %s", w.Code, w.Body.String())
	}
	if len(*seen) != 0 {
		t.Fatalf("proxied requests before readiness: %v", *seen)
	}
}

// startModule serves the contract control channel plus one ordinary route,
// recording every path it is asked for.
func startModule(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	mux := http.NewServeMux()
	mux.HandleFunc("/_dexus/init", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/api/data", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Path)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, &seen
}

func modulePort(t *testing.T, server *httptest.Server) int {
	t.Helper()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse module URL: %v", err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatalf("parse module port: %v", err)
	}
	return port
}

// TestControlChannelReachableOnlyDirectly pins the split the engine relies on:
// initModule talks to http://localhost:{port}/_dexus/init itself, so the
// contract handshake keeps working while the gateway refuses to forward it.
func TestControlChannelReachableOnlyDirectly(t *testing.T) {
	module, seen := startModule(t)
	proxy := &Proxy{moduleManager: fakeLocator{name: "demo", port: modulePort(t, module)}}

	// The engine's own direct call, exactly as internal/modules performs it.
	direct, err := http.Post(module.URL+"/_dexus/init", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("direct init call: %v", err)
	}
	defer direct.Body.Close()
	if direct.StatusCode != http.StatusOK {
		t.Fatalf("direct init call: got %d, want %d", direct.StatusCode, http.StatusOK)
	}
	if len(*seen) != 1 || (*seen)[0] != "/_dexus/init" {
		t.Fatalf("module did not observe the direct init call: %v", *seen)
	}

	// The same handshake through the gateway must not reach the module.
	res := httptest.NewRecorder()
	proxy.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/v1/demo/_dexus/init", strings.NewReader("{}")))
	if res.Code != http.StatusNotFound {
		t.Fatalf("proxied init call: got %d, want %d", res.Code, http.StatusNotFound)
	}
	if len(*seen) != 1 {
		t.Fatalf("proxy forwarded the control channel to the module: %v", *seen)
	}

	// A regular module route still proxies, proving the module is reachable and
	// only the control namespace is refused.
	res = httptest.NewRecorder()
	proxy.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/demo/api/data", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("proxied module route: got %d, want %d", res.Code, http.StatusOK)
	}
	if len(*seen) != 2 || (*seen)[1] != "/api/data" {
		t.Fatalf("module did not observe the proxied route: %v", *seen)
	}
}

// TestProxyRejectsControlNamespaceVariants covers the spellings a module router
// would still accept once forwarded.
func TestProxyRejectsControlNamespaceVariants(t *testing.T) {
	module, seen := startModule(t)
	proxy := &Proxy{moduleManager: fakeLocator{name: "demo", port: modulePort(t, module)}}

	for _, target := range []string{
		"/v1/demo/_dexus/init",
		"/v1/demo/_dexus",
		"/v1/demo/_DEXUS/init",
		"/v1/demo/_Dexus/Init",
		"/v1/demo//_dexus/init",
		"/v1/demo/api/../_dexus/init",
		"/v1/demo/%5Fdexus/init",
		"/v1/demo/_dexus/anything/else",
	} {
		res := httptest.NewRecorder()
		proxy.ServeHTTP(res, httptest.NewRequest(http.MethodPost, target, strings.NewReader("{}")))
		if res.Code != http.StatusNotFound {
			t.Fatalf("%s: got %d, want %d", target, res.Code, http.StatusNotFound)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("control-channel requests reached the module: %v", *seen)
	}

	// An unknown module answers 404 as well, so a probe cannot tell from the
	// status whether the module or only the channel is missing.
	res := httptest.NewRecorder()
	proxy.ServeHTTP(res, httptest.NewRequest(http.MethodPost, "/v1/absent/_dexus/init", strings.NewReader("{}")))
	if res.Code != http.StatusNotFound {
		t.Fatalf("unknown module: got %d, want %d", res.Code, http.StatusNotFound)
	}
}

// TestProxyAllowsSimilarModulePaths guards against over-blocking: only the
// module-root control namespace is reserved.
func TestProxyAllowsSimilarModulePaths(t *testing.T) {
	if isControlPath([]string{}) {
		t.Fatal("empty path treated as control channel")
	}
	for _, segments := range [][]string{
		{"_dexusx", "init"},
		{"api", "_dexus", "init"},
		{"dexus", "init"},
		{"_dexus.", "init"},
	} {
		if isControlPath(segments) {
			t.Fatalf("%v treated as control channel", segments)
		}
	}
	for _, segments := range [][]string{
		{"\\_dexus", "init"},
		{"api", "..\\_dexus", "init"},
	} {
		if !isControlPath(segments) {
			t.Fatalf("%v bypassed backslash control channel guard", segments)
		}
	}
}

func TestProxyReturns404ForReservedDexusPrefix(t *testing.T) {
	proxy := &Proxy{moduleManager: fakeLocator{name: "dexus", port: 1}}
	res := httptest.NewRecorder()
	proxy.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/dexus/anything", nil))
	if res.Code != http.StatusNotFound {
		t.Fatalf("/v1/dexus/anything: got %d, want 404", res.Code)
	}
}

func TestProxyStripsHostAdminTokenButKeepsModuleAuth(t *testing.T) {
	var gotAuth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	proxy := &Proxy{moduleManager: fakeLocator{name: "demo", port: modulePort(t, srv)}}
	proxy.SetAdminToken("host-secret-token")

	// Host admin Bearer token must be stripped before reaching the module.
	reqAdmin := httptest.NewRequest(http.MethodGet, "/v1/demo/api/data", nil)
	reqAdmin.Header.Set("Authorization", "Bearer host-secret-token")
	res := httptest.NewRecorder()
	proxy.ServeHTTP(res, reqAdmin)
	if res.Code != http.StatusOK {
		t.Fatalf("admin-auth request status=%d", res.Code)
	}
	if reqAdmin.URL.Path != "/v1/demo/api/data" {
		t.Fatalf("proxy mutated caller request path: %q", reqAdmin.URL.Path)
	}

	// Module's own Bearer token passes through intact.
	reqMod := httptest.NewRequest(http.MethodGet, "/v1/demo/api/data", nil)
	reqMod.Header.Set("Authorization", "Bearer qm_module_token")
	res2 := httptest.NewRecorder()
	proxy.ServeHTTP(res2, reqMod)
	if res2.Code != http.StatusOK {
		t.Fatalf("module-auth request status=%d", res2.Code)
	}

	if len(gotAuth) != 2 || gotAuth[0] != "" || gotAuth[1] != "Bearer qm_module_token" {
		t.Fatalf("unexpected upstream Authorization headers: %#v", gotAuth)
	}
}

func TestProxyRootAndRoutingErrorsAndHeaders(t *testing.T) {
	p := NewProxy(nil)
	if p == nil {
		t.Fatal("NewProxy returned nil")
	}

	// Root liveness banner
	rootRes := httptest.NewRecorder()
	p.ServeHTTP(rootRes, httptest.NewRequest(http.MethodGet, "/", nil))
	if rootRes.Code != http.StatusOK || !strings.Contains(rootRes.Body.String(), "Dexus is running") {
		t.Fatalf("root response: %d %q", rootRes.Code, rootRes.Body.String())
	}

	// Short path (< 2 parts) and unsupported API version
	for _, target := range []string{"/v1", "/v2/demo/ping"} {
		res := httptest.NewRecorder()
		p.ServeHTTP(res, httptest.NewRequest(http.MethodGet, target, nil))
		if res.Code != http.StatusNotFound {
			t.Fatalf("%s: got %d, want 404", target, res.Code)
		}
	}

	// Stopped module returns 503 and unknown module returns 404
	module, _ := startModule(t)
	stoppedProxy := &Proxy{moduleManager: fakeLocator{name: "demo", port: modulePort(t, module), status: modules.StatusStopped}}
	stoppedRes := httptest.NewRecorder()
	stoppedProxy.ServeHTTP(stoppedRes, httptest.NewRequest(http.MethodGet, "/v1/demo/ping", nil))
	if stoppedRes.Code != http.StatusServiceUnavailable {
		t.Fatalf("stopped module: got %d, want 503", stoppedRes.Code)
	}
	missingRes := httptest.NewRecorder()
	stoppedProxy.ServeHTTP(missingRes, httptest.NewRequest(http.MethodGet, "/v1/other/ping", nil))
	if missingRes.Code != http.StatusNotFound {
		t.Fatalf("missing module: got %d, want 404", missingRes.Code)
	}

	// Running module sets X-Dexus-Module, X-Dexus-Version
	runProxy := &Proxy{moduleManager: fakeLocator{name: "demo", port: modulePort(t, module)}}
	okRes := httptest.NewRecorder()
	runProxy.ServeHTTP(okRes, httptest.NewRequest(http.MethodGet, "/v1/demo/api/data", nil))
	if okRes.Code != http.StatusOK {
		t.Fatalf("running module: got %d", okRes.Code)
	}
	if okRes.Header().Get("X-Dexus-Module") != "demo" || okRes.Header().Get("X-Dexus-Version") != "v1" {
		t.Fatalf("unexpected proxy headers: %#v", okRes.Header())
	}
}

// A module of files only is running, but the embedding application serves it.
func TestModuleWithoutAServerIsNotABadGateway(t *testing.T) {
	p := &Proxy{moduleManager: fakeLocator{name: "site", status: modules.StatusRunning}}
	res := httptest.NewRecorder()
	p.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/site/", nil))
	if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), "no server of its own") {
		t.Fatalf("%d %q", res.Code, res.Body.String())
	}
}

// A page can put anything into a path, and the log may be a terminal.
func TestRejectedPathIsQuotedInTheLog(t *testing.T) {
	var out strings.Builder
	before := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(before)
	(&Proxy{moduleManager: fakeLocator{}}).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/x/_dexus/%1b]52;c;AAAA%07%0aforged", nil))
	if text := strings.TrimSuffix(out.String(), "\n"); !strings.Contains(text, "Rejected") || strings.ContainsAny(text, "\x1b\a\n") {
		t.Fatalf("%q", text)
	}
}

func TestProxyReturns502WhenRunningModuleRefusesConnection(t *testing.T) {
	deadSrv := httptest.NewServer(http.NewServeMux())
	deadPort := modulePort(t, deadSrv)
	deadSrv.Close()

	p := &Proxy{moduleManager: fakeLocator{name: "demo", port: deadPort, status: modules.StatusRunning}}
	res := httptest.NewRecorder()
	p.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/demo/api/data", nil))
	if res.Code != http.StatusBadGateway {
		t.Fatalf("dead module upstream status = %d, want 502; body=%q", res.Code, res.Body.String())
	}
	if !strings.Contains(res.Body.String(), "Bad gateway") {
		t.Fatalf("unexpected 502 body: %q", res.Body.String())
	}
}
