// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/consoleout"
)

type blockedConsole struct {
	open chan struct{}
	mu   sync.Mutex
	text strings.Builder
}

func (c *blockedConsole) Write(p []byte) (int, error) {
	<-c.open
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.Write(p)
}

func (c *blockedConsole) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String()
}

func TestABlockedConsoleHoldsUpNoRequest(t *testing.T) {
	console := &blockedConsole{open: make(chan struct{})}
	release := sync.OnceFunc(func() { close(console.open) })
	output, errorOutput := gin.DefaultWriter, gin.DefaultErrorWriter
	gin.DefaultWriter, gin.DefaultErrorWriter = console, console
	server := NewServer(&config.Config{Server: config.ServerConfig{Host: "127.0.0.1", Port: 33787}})
	gin.DefaultWriter, gin.DefaultErrorWriter = output, errorOutput
	server.router.GET("/panics", func(*gin.Context) { panic("for the test") })
	gateway := httptest.NewServer(server)
	t.Cleanup(gateway.Close)
	t.Cleanup(release)

	client := &http.Client{Timeout: 10 * time.Second}
	for path, want := range map[string]int{"/health": http.StatusOK, "/v1/modules": http.StatusOK, "/panics": http.StatusInternalServerError} {
		response, err := client.Get(gateway.URL + path)
		if err != nil {
			t.Fatalf("GET %s while the console is blocked: %v", path, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("GET %s = %d, want %d", path, response.StatusCode, want)
		}
	}
	if console.String() != "" {
		t.Fatal("the console is not blocked")
	}
	release()
	for deadline := time.Now().Add(10 * time.Second); strings.Count(console.String(), "[GIN]") < 3; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the access log has %q", console.String())
		}
	}
	if !strings.Contains(console.String(), "for the test") {
		t.Fatal("the reason of the panic is missing")
	}
}

func TestAccessLogLooksLikeGins(t *testing.T) {
	var ours, gins bytes.Buffer
	output := gin.DefaultWriter
	gin.DefaultWriter = &ours
	router := gin.New()
	router.Use(accessLog(new(consoleout.Output)), gin.LoggerWithWriter(&gins))
	gin.DefaultWriter = output
	router.GET("/ok", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	router.POST("/fails", func(c *gin.Context) {
		_ = c.Error(http.ErrBodyNotAllowed)
		c.Status(http.StatusTeapot)
	})
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "/ok?a=1&b=%20", nil),
		httptest.NewRequest(http.MethodPost, "/fails", nil),
		httptest.NewRequest(http.MethodDelete, "/missing", nil),
	} {
		router.ServeHTTP(httptest.NewRecorder(), request)
	}
	timing := regexp.MustCompile(`\d{4}/\d\d/\d\d - \d\d:\d\d:\d\d|\| +[0-9.]+[nµm]?s \|`)
	got, want := timing.ReplaceAllString(ours.String(), "~"), timing.ReplaceAllString(gins.String(), "~")
	want = strings.Replace(want, "?a=1&b=%20", "", 1) // a query can carry the credential of a module
	if got != want || strings.Count(got, "\n[GIN]") != 2 || strings.Count(got, "~") != 6 {
		t.Fatalf("access log:\n%q\nwant gin's:\n%q", got, want)
	}
}

func TestAccessLogColors(t *testing.T) {
	line := gin.LogFormatterParams{StatusCode: http.StatusNotFound, Method: http.MethodGet, Path: "/x", Latency: 90*time.Second + time.Millisecond}
	plain, colored := accessLogLine(line, false), accessLogLine(line, true)
	if strings.Contains(plain, "\x1b") || !strings.Contains(plain, "1m30s |") {
		t.Fatalf("plain line %q", plain)
	}
	for _, part := range []string{line.StatusCodeColor() + " 404 " + line.ResetColor(), line.MethodColor() + " GET     " + line.ResetColor()} {
		if !strings.Contains(colored, part) {
			t.Errorf("colored line %q lacks %q", colored, part)
		}
	}
	if text := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(colored, ""); text != plain {
		t.Fatalf("colored line without colors %q, want %q", text, plain)
	}
}
