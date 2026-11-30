// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A page the operator happens to visit can reach a loopback port, and
// multipart/form-data is CORS-safelisted, so no preflight stands in its way.
// The gate must therefore refuse browser-initiated writes on their own — before
// any token question, because the token is opt-in and usually unset.
func TestMutationFromBrowserAllowed(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		host    string
		site    string
		origin  string
		allowed bool
	}{
		{name: "engine's own page", method: http.MethodPost, host: "127.0.0.1:33787", site: "same-origin", allowed: true},
		{name: "DNS rebinding host", method: http.MethodPost, host: "attacker.example:33787", site: "same-origin", allowed: false},
		{name: "address bar or a tool", method: http.MethodPost, host: "127.0.0.1:33787", site: "none", allowed: true},
		{name: "another page on the same machine", method: http.MethodPost, host: "127.0.0.1:33787", site: "same-site", allowed: false},
		{name: "a page on the internet", method: http.MethodPost, host: "127.0.0.1:33787", site: "cross-site", allowed: false},
		{name: "delete from a foreign page", method: http.MethodDelete, host: "127.0.0.1:33787", site: "cross-site", allowed: false},
		{name: "curl, no browser headers", method: http.MethodPost, host: "127.0.0.1:33787", allowed: true},
		{name: "an old browser sending only Origin", method: http.MethodPost, host: "127.0.0.1:33787", origin: "http://evil.example", allowed: false},
		{name: "Origin matching the host", method: http.MethodPost, host: "127.0.0.1:33787", origin: "http://127.0.0.1:33787", allowed: true},
		{name: "unparseable Origin", method: http.MethodPost, host: "127.0.0.1:33787", origin: "http://a b c", allowed: false},
		{name: "reads stay open to anyone", method: http.MethodGet, host: "127.0.0.1:33787", site: "cross-site", allowed: true},
		{name: "preflight is not a write", method: http.MethodOptions, host: "127.0.0.1:33787", site: "cross-site", allowed: true},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			request := httptest.NewRequest(testCase.method, "/v1/modules/demo/start", nil)
			request.Host = testCase.host
			if testCase.site != "" {
				request.Header.Set("Sec-Fetch-Site", testCase.site)
			}
			if testCase.origin != "" {
				request.Header.Set("Origin", testCase.origin)
			}
			if got := mutationFromBrowserAllowed(request, true); got != testCase.allowed {
				t.Fatalf("allowed = %v, want %v", got, testCase.allowed)
			}
		})
	}
}

func TestMutationFromBrowserAllowedPreservesExternalBindBehavior(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/v1/modules/demo/start", nil)
	request.Host = "dexus.lan:33787"
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	if !mutationFromBrowserAllowed(request, false) {
		t.Fatal("same-origin request to an explicit external bind was rejected")
	}
}
