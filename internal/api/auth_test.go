// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// routerWithAuth mounts the control plane plus a stand-in for proxied module
// traffic behind adminAuth.
func routerWithAuth(token string, protectReads bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(adminAuth(token, protectReads, !protectReads))
	noContent := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	router.GET("/v1/info", noContent)
	router.GET("/v1/modules", noContent)
	router.POST("/v1/modules/demo/start", noContent)
	router.PUT("/v1/modules/demo/autostart", noContent)
	router.GET("/v1/p2p/status", noContent)
	router.GET("/v1/p2p/ws", noContent)
	router.GET("/health", noContent)
	// Reverse-proxy stand-ins.
	router.GET("/v1/public-module/data", noContent)
	router.POST("/v1/sample-agent/mcp", noContent)
	router.POST("/v1/sample-hook/sync", noContent)
	return router
}

func expectStatus(t *testing.T, router *gin.Engine, method, path, token string, want int) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	if res.Code != want {
		t.Fatalf("%s %s token=%q: got %d, want %d", method, path, token, res.Code, want)
	}
}

func TestAdminAuthProtectsRemoteManagementAPI(t *testing.T) {
	router := routerWithAuth("test-token", true)

	for _, tc := range []struct {
		method string
		path   string
		token  string
		want   int
	}{
		{http.MethodGet, "/v1/public-module/data", "", http.StatusNoContent},
		{http.MethodGet, "/v1/modules", "", http.StatusUnauthorized},
		{http.MethodGet, "/v1/modules", "test-token", http.StatusNoContent},
		{http.MethodPost, "/v1/modules/demo/start", "", http.StatusUnauthorized},
		{http.MethodPost, "/v1/modules/demo/start", "wrong", http.StatusUnauthorized},
		{http.MethodPost, "/v1/modules/demo/start", "test-token", http.StatusNoContent},
	} {
		expectStatus(t, router, tc.method, tc.path, tc.token, tc.want)
	}
}

// TestAdminAuthProtectsControlPlaneOnLoopback is the regression this gate exists
// for: module start/stop/autostart used to be callable by any local process, and
// by any web page through a form-style cross-origin POST.
func TestAdminAuthProtectsControlPlaneOnLoopback(t *testing.T) {
	router := routerWithAuth("test-token", false)

	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodPost, "/v1/modules/demo/start", http.StatusUnauthorized},
		{http.MethodPut, "/v1/modules/demo/autostart", http.StatusUnauthorized},
		// Control-plane reads stay open on loopback, as before.
		{http.MethodGet, "/v1/info", http.StatusNoContent},
		{http.MethodGet, "/v1/modules", http.StatusNoContent},
		{http.MethodGet, "/v1/p2p/status", http.StatusNoContent},
	} {
		expectStatus(t, router, tc.method, tc.path, "", tc.want)
	}
	expectStatus(t, router, http.MethodPost, "/v1/modules/demo/start", "test-token", http.StatusNoContent)
}

// Without an explicitly configured token the gateway keeps its established
// open behavior. Setting a token is what opts the operator into this gate.
func TestAdminAuthIsOptional(t *testing.T) {
	router := routerWithAuth("", false)

	expectStatus(t, router, http.MethodPost, "/v1/modules/demo/start", "", http.StatusNoContent)
	expectStatus(t, router, http.MethodPut, "/v1/modules/demo/autostart", "", http.StatusNoContent)
	expectStatus(t, router, http.MethodGet, "/v1/modules", "", http.StatusNoContent)
}

// TestAdminAuthLeavesForwardedTrafficAlone guards the carve-outs documented on
// adminAuth. Gating these would break every app that writes through the gateway
// and would cut off remote P2P peers, which cannot hold a local token.
func TestAdminAuthLeavesForwardedTrafficAlone(t *testing.T) {
	for _, protectReads := range []bool{false, true} {
		router := routerWithAuth("test-token", protectReads)
		for _, tc := range []struct {
			method string
			path   string
		}{
			{http.MethodPost, "/v1/sample-agent/mcp"},
			{http.MethodPost, "/v1/sample-hook/sync"},
			{http.MethodGet, "/v1/public-module/data"},
			{http.MethodGet, "/v1/p2p/ws"},
			{http.MethodGet, "/health"},
		} {
			expectStatus(t, router, tc.method, tc.path, "", http.StatusNoContent)
		}
	}
}

func TestAdminAuthBrowserGateOnlyCoversControlPlane(t *testing.T) {
	router := routerWithAuth("", false)

	for _, testCase := range []struct {
		path string
		want int
	}{
		{path: "/v1/modules/demo/start", want: http.StatusForbidden},
		{path: "/v1/sample-agent/mcp", want: http.StatusNoContent},
		{path: "/v1/sample-hook/sync", want: http.StatusNoContent},
	} {
		request := httptest.NewRequest(http.MethodPost, testCase.path, nil)
		request.Header.Set("Sec-Fetch-Site", "cross-site")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != testCase.want {
			t.Fatalf("POST %s: got %d, want %d", testCase.path, response.Code, testCase.want)
		}
	}
}

func TestAdminAuthRequiresBearerSchemePrefix(t *testing.T) {
	router := routerWithAuth("test-token", true)
	for _, rawAuth := range []string{
		"test-token",
		"Basic test-token",
		"bearer test-token",
		"Bearer",
		"Bearer wrong",
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/modules/demo/start", nil)
		req.Header.Set("Authorization", rawAuth)
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("Authorization=%q: got %d, want 401", rawAuth, res.Code)
		}
	}
}
