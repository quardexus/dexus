// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package api

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/quardexus/dexus/internal/config"
)

// Only the abort of a response goes on to net/http.
func TestPanicsAreAnsweredExceptAnAbortedResponse(t *testing.T) {
	server := NewServer(&config.Config{Server: config.ServerConfig{Host: "127.0.0.1", Port: 33787}})
	server.router.GET("/panic/:kind", func(c *gin.Context) {
		switch c.Param("kind") {
		case "abort":
			panic(http.ErrAbortHandler)
		case "error":
			panic(errors.New("boom"))
		default:
			panic([]string{"boom"}) // a value that cannot be compared
		}
	})
	gateway := httptest.NewServer(server)
	defer gateway.Close()

	for _, kind := range []string{"error", "value"} {
		response, err := http.Get(gateway.URL + "/panic/" + kind)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusInternalServerError {
			t.Fatalf("%s: status %d, want 500", kind, response.StatusCode)
		}
	}
	if response, err := http.Get(gateway.URL + "/panic/abort"); !errors.Is(err, io.EOF) {
		t.Fatalf("an aborted response was answered: %v, %v", response, err)
	}
}
