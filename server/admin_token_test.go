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
	self, err := os.Executable()
	require.NoError(t, err)
	for _, own := range []string{"", "module-own"} {
		t.Run("own="+own, func(t *testing.T) {
			dir := t.TempDir()
			srv, err := server.NewFromFile(filepath.Join(dir, "dexus.yml"))
			require.NoError(t, err)
			t.Cleanup(srv.Shutdown)
			argv := []string{self, "-test.run=^TestAdminTokenHelper$", "--"}
			console := &consolekit.Declaration{Schema: consolekit.SchemaVersion, Mode: consolekit.ModeNative,
				Renderer: consolekit.RendererPlain, Args: []string{"--console"}}
			require.NoError(t, srv.RegisterModuleWithLaunch("demo", "1.0.0", self, argv, dir, false, false, console))
			env := map[string]string{adminTokenHelperEnv: "1"}
			if own != "" {
				env["DEXUS_ADMIN_TOKEN"] = own
			}
			require.NoError(t, srv.SetModuleConfig("demo", server.ModuleConfig{Command: self, WorkDir: dir, Env: env}))
			require.NoError(t, srv.StartModule("demo"))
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
			require.Equal(t, "token="+own+";", string(body), "module process")

			process, err := srv.ModuleConsole("demo")
			require.NoError(t, err)
			var output bytes.Buffer
			process.SetStdout(&output)
			require.NoError(t, process.Run())
			require.Equal(t, "token="+own+";", output.String(), "module console")
		})
	}
}

func TestAdminTokenHelper(t *testing.T) {
	if os.Getenv(adminTokenHelperEnv) != "1" {
		return
	}
	seen := "token=" + os.Getenv("DEXUS_ADMIN_TOKEN") + ";"
	if os.Args[len(os.Args)-1] == "--console" {
		fmt.Print(seen)
		os.Exit(0)
	}
	_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, seen)
	}))
}
