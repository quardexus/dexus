// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package server_test

import (
	"bytes"
	"fmt"
	"io"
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

const adminTokenHelperEnv = "GO_WANT_DEXUS_ADMIN_TOKEN_HELPER"

// A module start can take seconds on a slow or loaded machine: the antivirus scans every fresh executable.
const startTimeout = 3 * time.Minute

// Whoever holds the admin token controls the engine.
func TestModuleProcessesDoNotInheritTheAdminToken(t *testing.T) {
	t.Setenv("DEXUS_ADMIN_TOKEN", "engine-secret")
	for _, own := range []string{"", "module-own"} {
		t.Run("own="+own, func(t *testing.T) {
			env := map[string]string{}
			if own != "" {
				env["DEXUS_ADMIN_TOKEN"] = own
			}
			srv := environmentServer(t, env)
			require.NoError(t, srv.StartModule("demo"))
			require.Equal(t, "token="+own+";", moduleSees(t, srv), "module process")
			require.Equal(t, "token="+own+";", moduleConsoleSees(t, srv), "module console")
		})
	}
}

func TestModuleProcessesDoNotInheritWhatTheHostHides(t *testing.T) {
	t.Setenv("HOST_ADMIN_TOKEN", "host-secret")
	hide := "HOST_ADMIN_TOKEN"
	if runtime.GOOS == "windows" {
		hide = "Host_Admin_Token" // names ignore case there
	}
	for _, own := range []string{"", "module-own"} {
		t.Run("own="+own, func(t *testing.T) {
			env := map[string]string{adminTokenHelperEnv: "HOST_ADMIN_TOKEN"}
			if own != "" {
				env["HOST_ADMIN_TOKEN"] = own
			}
			srv := environmentServer(t, env)
			srv.HideEnvironment(hide)
			require.NoError(t, srv.StartModule("demo"))
			require.Equal(t, "token="+own+";", moduleSees(t, srv), "module process")
			require.Equal(t, "token="+own+";", moduleConsoleSees(t, srv), "module console")
		})
	}
}

func TestHidingAVariableAppliesToARunningModuleFromItsNextStart(t *testing.T) {
	t.Setenv("HOST_ADMIN_TOKEN", "host-secret")
	srv := environmentServer(t, map[string]string{adminTokenHelperEnv: "HOST_ADMIN_TOKEN"})
	require.NoError(t, srv.StartModule("demo"))
	require.Equal(t, "token=host-secret;", moduleSees(t, srv))
	srv.HideEnvironment("HOST_ADMIN_TOKEN")
	require.Equal(t, "token=host-secret;", moduleSees(t, srv), "running module")
	require.Equal(t, "token=;", moduleConsoleSees(t, srv), "console of the running module")
	require.NoError(t, srv.StopModule("demo"))
	require.NoError(t, srv.StartModule("demo"))
	require.Equal(t, "token=;", moduleSees(t, srv), "module after a restart")
}

// environmentServer registers a module that reports the variable named by adminTokenHelperEnv.
func environmentServer(t *testing.T, env map[string]string) *server.Server {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	dir := t.TempDir()
	srv, err := server.NewFromFile(filepath.Join(dir, "dexus.yml"))
	require.NoError(t, err)
	t.Cleanup(srv.Shutdown)
	argv := []string{self, "-test.run=^TestAdminTokenHelper$", "--"}
	console := &consolekit.Declaration{Schema: consolekit.SchemaVersion, Mode: consolekit.ModeNative,
		Renderer: consolekit.RendererPlain, Args: []string{"--console"}}
	require.NoError(t, srv.RegisterModuleWithLaunch("demo", "1.0.0", self, argv, dir, false, false, console))
	if env[adminTokenHelperEnv] == "" {
		env[adminTokenHelperEnv] = "DEXUS_ADMIN_TOKEN"
	}
	require.NoError(t, srv.SetModuleConfig("demo", server.ModuleConfig{Command: self, WorkDir: dir, Env: env}))
	return srv
}

func moduleSees(t *testing.T, srv *server.Server) string {
	t.Helper()
	port := 0
	require.Eventually(t, func() bool {
		module := srv.ListModules()[0]
		port = module.Port
		return module.Status == "running"
	}, startTimeout, 25*time.Millisecond, "the module did not start")
	response, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return string(body)
}

func moduleConsoleSees(t *testing.T, srv *server.Server) string {
	t.Helper()
	process, err := srv.ModuleConsole("demo")
	require.NoError(t, err)
	var output bytes.Buffer
	process.SetStdout(&output)
	require.NoError(t, process.Run())
	return output.String()
}

func TestAdminTokenHelper(t *testing.T) {
	name := os.Getenv(adminTokenHelperEnv)
	if name == "" {
		return
	}
	seen := "token=" + os.Getenv(name) + ";"
	if os.Args[len(os.Args)-1] == "--console" {
		fmt.Print(seen)
		os.Exit(0)
	}
	_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, seen)
	}))
}
