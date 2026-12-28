// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/quardexus/dexus/internal/config"
)

// A page whose name was changed to a local address is the gateway's own origin
// for the browser. Only the name still tells them apart, for reads as well.
func TestControlPlaneRefusesPagesUnderAForeignName(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "0.0.0.0"} {
		server := NewServer(&config.Config{Server: config.ServerConfig{Host: host, Port: 33787}})
		for _, tc := range []struct {
			name, header, value string
			want                int
		}{
			{"evil.example:33787", "Sec-Fetch-Site", "same-origin", http.StatusForbidden},
			{"evil.example:33787", "User-Agent", "Mozilla/5.0", http.StatusForbidden},
			{"evil.example:33787", "User-Agent", "curl/8.0", http.StatusOK},
			{"localhost:33787", "Sec-Fetch-Site", "same-origin", http.StatusOK},
			{"192.168.1.5:33787", "Sec-Fetch-Site", "same-origin", http.StatusOK},
			{"[::1]:33787", "Sec-Fetch-Site", "none", http.StatusOK},
		} {
			request := httptest.NewRequest(http.MethodGet, "/v1/modules", nil)
			request.Host = tc.name
			request.Header.Set(tc.header, tc.value)
			answer := httptest.NewRecorder()
			server.ServeHTTP(answer, request)
			if answer.Code != tc.want {
				t.Errorf("bound to %s: %s with %s %s got %d, want %d", host, tc.name, tc.header, tc.value, answer.Code, tc.want)
			}
		}
	}
}
