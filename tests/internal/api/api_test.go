// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/api"
	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewServer(t *testing.T) {
	cfg := &config.Config{
		Server: config.ServerConfig{
			Port: 8080,
		},
	}

	server := api.NewServer(cfg)

	assert.NotNil(t, server)
}

func TestHandleInfo(t *testing.T) {
	cfg := &config.Config{
		Server: config.ServerConfig{
			Port: 9999,
		},
	}

	server := api.NewServer(cfg)

	req, err := http.NewRequest("GET", "/v1/info", nil)
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	server.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))

	var response api.InfoResponse
	err = json.Unmarshal(rr.Body.Bytes(), &response)
	require.NoError(t, err)

	assert.Equal(t, "Dexus", response.Name)
	assert.Equal(t, version.GetVersion(), response.Version)
	assert.Equal(t, "running", response.Status)
	assert.Equal(t, runtime.GOOS, response.System.OS)
	assert.Equal(t, runtime.GOARCH, response.System.Architecture)
	assert.Equal(t, runtime.Version(), response.System.GoVersion)
	assert.Equal(t, 9999, response.System.Port)
	assert.WithinDuration(t, time.Now(), response.Timestamp, time.Second)
}

func TestHandleHealth(t *testing.T) {
	cfg := &config.Config{
		Server: config.ServerConfig{Port: 8080},
	}

	server := api.NewServer(cfg)

	req, err := http.NewRequest("GET", "/health", nil)
	require.NoError(t, err)

	rr := httptest.NewRecorder()
	server.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, "application/json; charset=utf-8", rr.Header().Get("Content-Type"))

	var response map[string]interface{}
	err = json.Unmarshal(rr.Body.Bytes(), &response)
	require.NoError(t, err)

	assert.Equal(t, "healthy", response["status"])
	assert.Contains(t, response, "timestamp")
}

func TestInfoResponse(t *testing.T) {
	response := api.InfoResponse{
		Name:      "Test",
		Version:   "1.0.0",
		Status:    "ok",
		Timestamp: time.Now(),
		System: api.SystemInfo{
			OS:           "linux",
			Architecture: "amd64",
			GoVersion:    "go1.21",
			Port:         8080,
		},
	}

	assert.Equal(t, "Test", response.Name)
	assert.Equal(t, "linux", response.System.OS)
	assert.Equal(t, 8080, response.System.Port)
}

func TestSystemInfo(t *testing.T) {
	info := api.SystemInfo{
		OS:           "windows",
		Architecture: "amd64",
		GoVersion:    "go1.20",
		Port:         3000,
	}

	assert.Equal(t, "windows", info.OS)
	assert.Equal(t, "amd64", info.Architecture)
	assert.Equal(t, "go1.20", info.GoVersion)
	assert.Equal(t, 3000, info.Port)
}

func TestRoutes(t *testing.T) {
	const adminToken = "test-admin-token"
	cfg := &config.Config{
		Server: config.ServerConfig{Port: 8080, AdminToken: adminToken},
	}

	server := api.NewServer(cfg)

	tests := []struct {
		name           string
		method         string
		path           string
		authorized     bool
		expectedStatus int
	}{
		{"Info endpoint", "GET", "/v1/info", false, http.StatusOK},
		{"Health endpoint", "GET", "/health", false, http.StatusOK},
		{"Unknown endpoint", "GET", "/unknown", false, http.StatusNotFound},
		// The control plane authenticates before it routes, so an unauthenticated
		// write is rejected without disclosing whether the route exists.
		{"Write without the admin token", "POST", "/v1/info", false, http.StatusUnauthorized},
		{"Wrong method on info", "POST", "/v1/info", true, http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(tt.method, tt.path, nil)
			require.NoError(t, err)
			if tt.authorized {
				req.Header.Set("Authorization", "Bearer "+adminToken)
			}

			rr := httptest.NewRecorder()
			server.ServeHTTP(rr, req)

			assert.Equal(t, tt.expectedStatus, rr.Code)
		})
	}
}
