// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package server_test

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/quardexus/dexus/consolekit"
	"github.com/quardexus/dexus/server"
	"github.com/stretchr/testify/require"
)

const consoleCommandHelperEnv = "GO_WANT_DEXUS_CONSOLE_COMMAND_HELPER"

// A command that names one executable is not split at the spaces in its path.
func TestModuleConsoleKeepsSpacesInTheCommandPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my apps", "demo")
	filename := "native helper"
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}
	executable := filepath.Join(dir, "bin", filename)
	self, err := os.Executable()
	require.NoError(t, err)
	content, err := os.ReadFile(self)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(executable), 0o755))
	require.NoError(t, os.WriteFile(executable, content, 0o755))

	srv, err := server.NewFromFile(filepath.Join(dir, "dexus.yml"))
	require.NoError(t, err)
	t.Cleanup(srv.Shutdown)
	selector := "-test.run=^TestConsoleCommandHelper$"
	command := filepath.Join("${APP_DIR}", "bin", filename)
	console := &consolekit.Declaration{Schema: consolekit.SchemaVersion, Mode: consolekit.ModeNative,
		Renderer: consolekit.RendererPlain, Args: []string{selector, "--", "--console"}}
	require.NoError(t, srv.RegisterModuleWithConsole("demo", "1.0.0", command, dir, false, false, console))
	require.NoError(t, srv.SetModuleConfig("demo", server.ModuleConfig{Command: command, WorkDir: dir,
		Args: []string{selector}, Env: map[string]string{consoleCommandHelperEnv: "1"}}))
	require.NoError(t, srv.StartModule("demo"))
	require.Eventually(t, func() bool { return srv.ListModules()[0].Status == "running" },
		startTimeout, 25*time.Millisecond, "the module did not start")

	process, err := srv.ModuleConsole("demo")
	require.NoError(t, err)
	var output bytes.Buffer
	process.SetStdout(&output)
	require.NoError(t, process.Run())
	require.Equal(t, "console of native helper", output.String())
}

func TestConsoleCommandHelper(t *testing.T) {
	if os.Getenv(consoleCommandHelperEnv) != "1" {
		return
	}
	if os.Args[len(os.Args)-1] == "--console" {
		name := filepath.Base(os.Args[0])
		fmt.Print("console of ", name[:len(name)-len(filepath.Ext(name))])
		os.Exit(0)
	}
	_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.NotFoundHandler())
}
