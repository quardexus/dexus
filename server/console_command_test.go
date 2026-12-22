// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package server_test

import (
	"bytes"
	"encoding/json"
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

const (
	consoleCommandHelperEnv   = "GO_WANT_DEXUS_CONSOLE_COMMAND_HELPER"
	commandArgumentsHelperEnv = "GO_WANT_DEXUS_COMMAND_ARGUMENTS_HELPER"
)

// A command that names one executable is not split at the spaces in its path.
func TestModuleConsoleKeepsSpacesInTheCommandPath(t *testing.T) {
	for name, folder := range map[string]string{"from the placeholder": "${APP_DIR}/bin", "from the module folder": "bin"} {
		t.Run(name, func(t *testing.T) { moduleConsoleKeepsSpaces(t, folder) })
	}
}

func moduleConsoleKeepsSpaces(t *testing.T, folder string) {
	dir := filepath.Join(t.TempDir(), "my apps", "demo")
	filename := "native helper"
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}
	copySelf(t, filepath.Join(dir, "bin", filename))

	srv, err := server.NewFromFile(filepath.Join(dir, "dexus.yml"))
	require.NoError(t, err)
	t.Cleanup(srv.Shutdown)
	selector := "-test.run=^TestConsoleCommandHelper$"
	command := filepath.Join(filepath.FromSlash(folder), filename)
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

func copySelf(t *testing.T, target string) {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	content, err := os.ReadFile(self)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o755))
	require.NoError(t, os.WriteFile(target, content, 0o755))
}

// A folder with spaces must not split a command that contains its placeholder.
func TestCommandWithArgumentsRunsInAFolderWithSpaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my apps", "demo")
	filename := "tool"
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}
	copySelf(t, filepath.Join(dir, "bin", filename))
	srv, err := server.NewFromFile(filepath.Join(dir, "dexus.yml"))
	require.NoError(t, err)
	t.Cleanup(srv.Shutdown)
	selector := "-test.run=^TestCommandArgumentsHelper$"
	command := "${APP_DIR}/bin/" + filename + "  " + selector + " -- --root=${APP_DIR}/data --port=${PORT}"
	console := &consolekit.Declaration{Schema: consolekit.SchemaVersion, Mode: consolekit.ModeNative,
		Renderer: consolekit.RendererPlain, Args: []string{"--console"}}
	require.NoError(t, srv.RegisterModuleWithConsole("demo", "1.0.0", command, dir, false, false, console))
	require.NoError(t, srv.SetModuleConfig("demo", server.ModuleConfig{Command: command, WorkDir: dir,
		Env: map[string]string{commandArgumentsHelperEnv: "1"}}))
	require.NoError(t, srv.StartModule("demo"))
	var module server.ModuleInfo
	require.Eventually(t, func() bool {
		module = srv.ListModules()[0]
		return module.Status == "running" || module.LastError != ""
	}, startTimeout, 25*time.Millisecond, "the module did not start")
	require.Empty(t, module.LastError)
	want := []string{selector, "--", "--root=" + dir + "/data", fmt.Sprintf("--port=%d", module.Port)}

	response, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", module.Port))
	require.NoError(t, err)
	defer response.Body.Close()
	var arguments []string
	require.NoError(t, json.NewDecoder(response.Body).Decode(&arguments))
	require.Equal(t, want, arguments, "module process")

	process, err := srv.ModuleConsole("demo")
	require.NoError(t, err)
	var output bytes.Buffer
	process.SetStdout(&output)
	require.NoError(t, process.Run())
	arguments = nil
	require.NoError(t, json.Unmarshal(output.Bytes(), &arguments))
	require.Equal(t, append(want, "--console"), arguments, "module console")
}

func TestCommandArgumentsHelper(t *testing.T) {
	if os.Getenv(commandArgumentsHelperEnv) != "1" {
		return
	}
	arguments, _ := json.Marshal(os.Args[1:])
	if os.Args[len(os.Args)-1] == "--console" {
		_, _ = os.Stdout.Write(arguments)
		os.Exit(0)
	}
	_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(arguments)
	}))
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
