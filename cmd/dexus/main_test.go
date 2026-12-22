// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const runMainEnv = "GO_WANT_DEXUS_MAIN"

func TestMain(m *testing.M) {
	if os.Getenv(runMainEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestBusyPortEndsTheProgramBeforeAnythingStarts(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	dir := t.TempDir()
	config := fmt.Sprintf("server:\n  host: 127.0.0.1\n  port: %d\nmodules:\n  - name: demo\n    command: \"\"\n    autostart: true\n",
		busy.Addr().(*net.TCPAddr).Port)
	path := filepath.Join(dir, "dexus.yml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	program := exec.CommandContext(ctx, self, "-config", path, "-no-tui")
	program.Dir = dir
	program.Env = append(os.Environ(), runMainEnv+"=1")
	output, err := program.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the program ended with %v, want exit code 1\n%s", err, output)
	}
	if !strings.Contains(string(output), "Server startup error: listen tcp") {
		t.Fatalf("the reason is missing:\n%s", output)
	}
	if strings.Contains(string(output), "Autostarting module") {
		t.Fatalf("a module was started without a gateway:\n%s", output)
	}
}

func TestServeReportsOnlyAFailureAndThenEndsTheTUI(t *testing.T) {
	start := func() (*http.Server, net.Listener, context.Context, <-chan error) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: http.NotFoundHandler()}
		tui, endTUI := context.WithCancel(context.Background())
		t.Cleanup(endTUI)
		return server, listener, tui, serve(server, listener, endTUI)
	}

	_, listener, tui, failed := start()
	_ = listener.Close()
	select {
	case <-tui.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("a failed gateway left the TUI running")
	}
	select {
	case err := <-failed:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("reported %v", err)
		}
	default:
		t.Fatal("the TUI ended before the failure was reported")
	}

	server, _, tui, failed := start()
	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-failed:
		t.Fatalf("a shutdown was reported as a failure: %v", err)
	case <-tui.Done():
		t.Fatal("a shutdown ended the TUI")
	case <-time.After(200 * time.Millisecond):
	}
}
