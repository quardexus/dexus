// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package server_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/quardexus/dexus/plexus"
	"github.com/quardexus/dexus/server"
	"github.com/stretchr/testify/require"
)

func moduleOrder(t *testing.T, host *server.ModuleHost, tool, name string) plexus.Outcome {
	t.Helper()
	args, err := json.Marshal(map[string]string{"name": name})
	require.NoError(t, err)
	return host.Execute(context.Background(), plexus.Caller{}, plexus.Call{Tool: tool, Args: args})
}

// Parameters and arguments may hold passwords, and folders name people.
func TestOtherDevicesSeeNoParametersOfModules(t *testing.T) {
	folder := t.TempDir()
	srv, err := server.NewFromFile(freePortsConfig(t, folder))
	require.NoError(t, err)
	t.Cleanup(srv.Shutdown)
	require.NoError(t, srv.RegisterModule("site", "1.2.3", "", folder, false, true))
	require.NoError(t, srv.SetModuleConfig("site", server.ModuleConfig{Version: "1.2.3", WorkDir: folder,
		Args: []string{"--token", "hunter2"}, Parameters: map[string]any{"password": "hunter2"}}))
	out := moduleOrder(t, server.NewModuleHost(srv), "modules.list", "")
	require.Empty(t, out.Error)
	require.JSONEq(t, `[{"name":"site","version":"1.2.3","status":"stopped"}]`, string(out.Result))
}

// The other device hears how the start ended, not that it began.
func TestOrderedStartIsAnsweredWhenItIsOver(t *testing.T) {
	folder := t.TempDir()
	srv, err := server.NewFromFile(freePortsConfig(t, folder))
	require.NoError(t, err)
	t.Cleanup(srv.Shutdown)
	self, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, srv.RegisterModuleWithLaunch("broken", "1.0.0", self, []string{self, "-test.list=^$"}, folder, false, false, nil))
	require.NoError(t, srv.RegisterModule("missing", "1.0.0", filepath.Join(folder, "nothing"), folder, false, false))
	require.NoError(t, srv.RegisterModule("site", "1.0.0", "", folder, false, true))
	host := server.NewModuleHost(srv)
	for _, name := range []string{"broken", "missing"} {
		require.NotEmpty(t, moduleOrder(t, host, "modules.start", name).Error, name)
	}
	before := host.Look(context.Background(), "module:site")
	require.Empty(t, moduleOrder(t, host, "modules.start", "site").Error)
	require.Equal(t, before, host.Look(context.Background(), "module:site"), "that a module runs is no state of the disk")
	require.NotEqual(t, before, host.Look(context.Background(), "module:none"))
}
