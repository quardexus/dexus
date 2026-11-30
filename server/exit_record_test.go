// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package server_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/quardexus/dexus/server"
	"github.com/stretchr/testify/require"
)

// A native module that ends while it starts keeps its record (status, exit
// error, captured output) until the next start or stop, so the embedding host
// can say why it does not run. Stopping only clears the record, with the
// "not running" error callers already treat as stopped.
func TestNativeExitKeepsRecordUntilStopOrStart(t *testing.T) {
	temp := t.TempDir()
	source := filepath.Join(temp, "crash.go")
	require.NoError(t, os.WriteFile(source, []byte(`package main
import ("fmt"; "net/http"; "os")
func main() {
	fmt.Println("crash helper on port", os.Getenv("PORT"))
	http.HandleFunc("GET /", func(http.ResponseWriter, *http.Request) {})
	http.HandleFunc("/_dexus/init", func(http.ResponseWriter, *http.Request) {})
	_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), nil)
}`), 0600))
	binary := filepath.Join(temp, "crash")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, source)
	build.Dir = temp
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	output, err := build.CombinedOutput()
	require.NoError(t, err, string(output))

	srv, err := server.NewFromFile(filepath.Join(temp, "dexus.yml"))
	require.NoError(t, err)
	t.Cleanup(srv.Shutdown)
	require.NoError(t, srv.RegisterModule("crash", "1.0.0", binary, temp, false, false))
	record := func() server.ModuleInfo {
		for _, module := range srv.ListModules() {
			if module.Name == "crash" {
				return module
			}
		}
		t.Fatal("module disappeared from the configuration")
		return server.ModuleInfo{}
	}

	for start := 1; start <= 2; start++ {
		require.NoError(t, srv.StartModule("crash"))
		require.Eventually(t, func() bool { return record().Status == "error" }, 20*time.Second, 10*time.Millisecond)
		// The record stays: it is not dropped right after the exit.
		time.Sleep(200 * time.Millisecond)
		exited := record()
		require.Equal(t, "error", exited.Status)
		require.Equal(t, "exit status 2", exited.LastError)
		require.Zero(t, exited.PID)
		require.Zero(t, exited.Port)
		logs := strings.Join(srv.GetLogs("crash"), "\n")
		require.Equal(t, 1, strings.Count(logs, "crash helper on port"), "each start keeps only its own output")
		require.Contains(t, logs, `[stderr] panic: pattern "/_dexus/init"`)
		require.Equal(t, 0, srv.RunningCount())
		// Start replaces the record on the next round.
	}

	err = srv.StopModule("crash")
	require.ErrorContains(t, err, "not running")
	cleared := record()
	require.Equal(t, "stopped", cleared.Status)
	require.Empty(t, cleared.LastError)
	require.Empty(t, srv.GetLogs("crash"))
	require.ErrorContains(t, srv.StopModule("crash"), "not running")
}
