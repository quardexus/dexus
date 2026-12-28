// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/quardexus/dexus/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DEXUS_HOST and DEXUS_PORT count for one run, also when the configuration is saved.
func TestEnvironmentAddressIsNotSaved(t *testing.T) {
	const wantHost, wantPort = "192.168.1.5", 41000
	existing := "server:\n  host: " + wantHost + "\n  port: 41000\n"
	for name, tc := range map[string]struct {
		file, envHost, envPort string
		change                 func(*config.ServerConfig)
		host                   string
		port                   int
	}{
		"both":              {file: existing, envHost: "0.0.0.0", envPort: "45000", host: wantHost, port: wantPort},
		"host only":         {file: existing, envHost: "0.0.0.0", host: wantHost, port: wantPort},
		"port only":         {file: existing, envPort: "45000", host: wantHost, port: wantPort},
		"file without host": {file: "server:\n  port: 41000\n", envHost: "0.0.0.0", host: "127.0.0.1", port: wantPort},
		"new file":          {envHost: "0.0.0.0", envPort: "45000", host: "127.0.0.1", port: 33787},
		"port changed later": {file: existing, envHost: "0.0.0.0", envPort: "45000",
			change: func(server *config.ServerConfig) { server.Port = 46000 }, host: wantHost, port: 46000},
		"host changed later": {file: existing, envHost: "0.0.0.0", envPort: "45000",
			change: func(server *config.ServerConfig) { server.Host = "::1" }, host: "::1", port: wantPort},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dexus.yml")
			if tc.file != "" {
				require.NoError(t, os.WriteFile(path, []byte(tc.file), 0o600))
			}
			t.Setenv("DEXUS_HOST", tc.envHost)
			t.Setenv("DEXUS_PORT", tc.envPort)
			cfg, err := config.LoadFromFile(path)
			require.NoError(t, err)
			if tc.envHost != "" {
				assert.Equal(t, tc.envHost, cfg.Server.Host, "this run listens on the given host")
			}
			if tc.envPort != "" {
				assert.Equal(t, 45000, cfg.Server.Port, "this run listens on the given port")
			}
			if tc.change != nil {
				tc.change(&cfg.Server)
			}
			require.NoError(t, cfg.AddModule(config.Module{Name: "demo", Command: "demo.exe"}))
			require.NoError(t, cfg.UpdateModuleAutostart("demo", true))

			t.Setenv("DEXUS_HOST", "")
			t.Setenv("DEXUS_PORT", "")
			later, err := config.LoadFromFile(path)
			require.NoError(t, err)
			assert.Equal(t, tc.host, later.Server.Host)
			assert.Equal(t, tc.port, later.Server.Port)
			require.Len(t, later.Modules, 1)
		})
	}
}

// A token that an earlier version stored stays as it is.
func TestEnvironmentAdminTokenIsNotSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dexus.yml")
	secrets := filepath.Join(filepath.Dir(path), "dexus.secrets.json")
	require.NoError(t, os.WriteFile(secrets, []byte(`{"version":1,"admin_token":"stored-token","apps":{}}`), 0o600))
	t.Setenv(config.AdminTokenEnv, "one-run-token")
	cfg, err := config.LoadFromFile(path)
	require.NoError(t, err)
	require.Equal(t, "one-run-token", cfg.Server.AdminToken)
	require.NoError(t, cfg.AddModule(config.Module{Name: "demo", Command: "demo.exe"}))
	secret := "module-secret"
	require.NoError(t, cfg.UpdateModuleRuntime("demo", config.ModuleRuntimeUpdate{Command: "demo.exe", SecretEnv: map[string]*string{"TOKEN": &secret}}))

	for _, file := range []string{path, secrets} {
		raw, err := os.ReadFile(file)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "one-run-token")
	}
	raw, err := os.ReadFile(secrets)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "stored-token")
	assert.Contains(t, string(raw), secret)
}
