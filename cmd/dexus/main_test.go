// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quardexus/dexus/tests/freeports"
)

const (
	runMainEnv = "GO_WANT_DEXUS_MAIN"
	moduleArg  = "dexus-test-module"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == moduleArg {
		runModule(os.Args[2])
	}
	if os.Getenv(runMainEnv) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// A mistyped command must not start a gateway or leave a configuration behind.
func TestUnknownCommandsStartNothing(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args, says string
		code       int
	}{
		{"status", `unknown command "status"`, 2},
		{"pleuxs status", `unknown command "pleuxs"`, 2},
		{"plexus status", "no configuration of a Dexus here", 1},
	} {
		dir := t.TempDir()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		program := exec.CommandContext(ctx, self, strings.Fields(tc.args)...)
		program.Dir, program.Env = dir, append(os.Environ(), runMainEnv+"=1")
		output, err := program.CombinedOutput()
		cancel()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != tc.code || !strings.Contains(string(output), tc.says) {
			t.Errorf("dexus %s ended with %v:\n%s", tc.args, err, output)
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
			t.Errorf("dexus %s left %v behind", tc.args, left)
		}
	}
}

func TestPlexusCommandNamesItsUsageOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dexus.yml")
	if err := os.WriteFile(path, []byte("modules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := plexusCommand(path, []string{"stauts"}, &out); err == nil || err.Error() != `unknown plexus command "stauts"` || strings.Count(out.String(), "Usage: dexus plexus") != 1 {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if err := plexusCommand(path, []string{"accept", "home"}, &out); err == nil || err.Error() != "say on or off" {
		t.Fatalf("accept without a word: %v", err)
	}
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

func runModule(role string) {
	go func() { _ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.NotFoundHandler()) }()
	for i := 0; role == "talks"; i++ {
		fmt.Printf("talks %d\n", i)
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Minute) // an end even if the test is killed
	os.Exit(0)
}

// The same as a console in which a user selects text: nobody reads what the program writes.
func TestAnUnreadConsoleHoldsUpNothing(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	port, _ := freeports.Range(t, 1)
	start, end := freeports.Range(t, 11)
	config := fmt.Sprintf("server:\n  host: 127.0.0.1\n  port: %d\n  internal_port_range: {start: %d, end: %d}\nmodules:\n", port, start, end)
	for _, role := range []string{"talks", "quiet"} {
		config += fmt.Sprintf("  - name: %s\n    command: [%q, %s, %s]\n    workdir: %q\n    autostart: %t\n", role, self, moduleArg, role, dir, role == "talks")
	}
	path := filepath.Join(dir, "dexus.yml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	program := exec.Command(self, "-config", path, "-no-tui")
	program.Dir = dir
	program.Env = append(os.Environ(), runMainEnv+"=1")
	console, err := program.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := program.Start(); err != nil {
		t.Fatal(err)
	}
	read := make(chan string, 1)
	readConsole := sync.OnceFunc(func() {
		go func() {
			text, _ := io.ReadAll(console)
			read <- string(text)
		}()
	})
	stop := sync.OnceValue(func() string {
		readConsole()
		_ = program.Process.Kill()
		text := <-read
		_ = program.Wait()
		return text
	})
	t.Cleanup(func() { stop() })

	client := &http.Client{Timeout: 15 * time.Second}
	call := func(method, path string) string {
		t.Helper()
		request, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("%s %s: %d %s, %v", method, path, response.StatusCode, body, err)
		}
		return string(body)
	}
	awaitRunning := func(name string) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(50 * time.Millisecond) {
			var modules map[string]struct{ Status string }
			if err := json.Unmarshal([]byte(call(http.MethodGet, "/v1/modules")), &modules); err != nil {
				t.Fatal(err)
			}
			if modules[name].Status == "running" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s is %s", name, modules[name].Status)
			}
		}
	}
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if connection, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			_ = connection.Close()
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the gateway did not start")
		}
	}
	const requests = 1500 // their log is larger than any pipe
	for range requests {
		call(http.MethodGet, "/health")
	}
	awaitRunning("talks")
	call(http.MethodPost, "/v1/modules/quiet/start")
	awaitRunning("quiet")
	call(http.MethodPost, "/v1/modules/talks/stop")
	call(http.MethodPost, "/v1/modules/quiet/stop")

	readConsole()
	time.Sleep(time.Second)
	text := stop()
	if logged := strings.Count(text, `"/health"`); logged != requests {
		t.Fatalf("the console got %d of %d requests later", logged, requests)
	}
	for _, line := range []string{"talks 0\n", "talks 1\n", "Stopping module quiet"} {
		if !strings.Contains(text, line) {
			t.Fatalf("the console never got %q", line)
		}
	}
}
