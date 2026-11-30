// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quardexus/dexus/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad(t *testing.T) {
	t.Run("Default configuration", func(t *testing.T) {
		cfg, err := config.LoadFromFile(filepath.Join(t.TempDir(), "dexus.yml"))
		require.NoError(t, err)
		assert.NotNil(t, cfg)
		assert.Equal(t, 33787, cfg.Server.Port)
	})

	t.Run("Environment variable PORT override", func(t *testing.T) {
		// Save original value
		originalPort := os.Getenv("DEXUS_PORT")
		defer func() {
			if originalPort != "" {
				os.Setenv("DEXUS_PORT", originalPort)
			} else {
				os.Unsetenv("DEXUS_PORT")
			}
		}()

		// Set test value
		os.Setenv("DEXUS_PORT", "8080")

		cfg, err := config.LoadFromFile(filepath.Join(t.TempDir(), "dexus.yml"))
		require.NoError(t, err)
		assert.Equal(t, 8080, cfg.Server.Port)
	})

	t.Run("Invalid port in environment", func(t *testing.T) {
		// Save original value
		originalPort := os.Getenv("DEXUS_PORT")
		defer func() {
			if originalPort != "" {
				os.Setenv("DEXUS_PORT", originalPort)
			} else {
				os.Unsetenv("DEXUS_PORT")
			}
		}()

		// Set invalid value
		os.Setenv("DEXUS_PORT", "invalid")

		cfg, err := config.LoadFromFile(filepath.Join(t.TempDir(), "dexus.yml"))
		require.NoError(t, err)
		// Should fall back to default
		assert.Equal(t, 33787, cfg.Server.Port)
	})
}

func TestMutationsPersistToLoadedPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom", "dexus.yml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	cfg, err := config.LoadFromFile(path)
	require.NoError(t, err)

	require.NoError(t, cfg.AddModule(config.Module{
		Name: "clock", Command: "clock.exe", Version: "1.0.0",
	}))

	reloaded, err := config.LoadFromFile(path)
	require.NoError(t, err)
	require.Len(t, reloaded.Modules, 1)
	assert.Equal(t, "clock", reloaded.Modules[0].Name)
}

func TestLaunchProfileIsScopedPersistedAndPreservedAcrossPackageUpdate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.yml")
	cfg, err := config.LoadFromFile(path)
	require.NoError(t, err)
	require.NoError(t, cfg.AddModule(config.Module{Name: "alpha", Command: "alpha.exe", Version: "1.0.0"}))
	require.NoError(t, cfg.AddModule(config.Module{Name: "beta", Command: "beta.exe", Version: "1.0.0"}))

	secret := "alpha-secret-value"
	require.NoError(t, cfg.UpdateModuleRuntime("alpha", config.ModuleRuntimeUpdate{
		Command: "alpha.exe", Version: "1.0.0",
		Args: []string{"-config", `C:\apps\alpha.json`},
		Env:  map[string]string{"ALPHA_MODE": "local"},
		SecretEnv: map[string]*string{
			"ALPHA_TOKEN": &secret,
		},
	}))

	alpha, ok := cfg.ResolveModule("alpha")
	require.True(t, ok)
	assert.Equal(t, []string{"-config", `C:\apps\alpha.json`}, alpha.Args)
	assert.Equal(t, "local", alpha.Env["ALPHA_MODE"])
	assert.Equal(t, secret, alpha.Env["ALPHA_TOKEN"])
	beta, ok := cfg.ResolveModule("beta")
	require.True(t, ok)
	assert.Empty(t, beta.Args)
	assert.Empty(t, beta.Env)

	settings, ok := cfg.GetModuleSettings("alpha")
	require.True(t, ok)
	assert.Equal(t, []string{"ALPHA_TOKEN"}, settings.SecretEnvKeys)
	assert.NotContains(t, settings.Env, "ALPHA_TOKEN")

	yamlBytes, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(yamlBytes), secret)
	assert.Contains(t, string(yamlBytes), "launch_profiles:")
	secretBytes, err := os.ReadFile(filepath.Join(dir, "dexus.secrets.json"))
	require.NoError(t, err)
	assert.Contains(t, string(secretBytes), secret)

	reloaded, err := config.LoadFromFile(path)
	require.NoError(t, err)
	alpha, ok = reloaded.ResolveModule("alpha")
	require.True(t, ok)
	assert.Equal(t, secret, alpha.Env["ALPHA_TOKEN"])

	// Package metadata can change without erasing the host-owned alias profile.
	require.NoError(t, reloaded.UpdateModuleConfig("alpha", "alpha-v2.exe", dir, "2.0.0", true, true, map[string]interface{}{}))
	alpha, ok = reloaded.ResolveModule("alpha")
	require.True(t, ok)
	assert.Equal(t, "alpha-v2.exe", alpha.Module.Command)
	assert.Equal(t, []string{"-config", `C:\apps\alpha.json`}, alpha.Args)
	assert.Equal(t, secret, alpha.Env["ALPHA_TOKEN"])
}

func TestRuntimeAndSecretUpdatesSurviveReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.yml")
	cfg, err := config.LoadFromFile(path)
	require.NoError(t, err)
	require.NoError(t, cfg.AddModule(config.Module{Name: "durable", Command: "old.exe", Version: "1.0.0"}))
	secret := "durable-secret"
	require.NoError(t, cfg.UpdateModuleRuntime("durable", config.ModuleRuntimeUpdate{
		Command: "new.exe", WorkDir: dir, Version: "2.0.0", Autostart: true, Frontend: true,
		Parameters: map[string]interface{}{"durable": true}, Args: []string{"--durable"},
		Env: map[string]string{"DURABLE": "true"}, SecretEnv: map[string]*string{"TOKEN": &secret},
	}))

	reloaded, err := config.LoadFromFile(path)
	require.NoError(t, err)
	runtime, ok := reloaded.ResolveModule("durable")
	require.True(t, ok)
	assert.Equal(t, "new.exe", runtime.Module.Command)
	assert.Equal(t, "2.0.0", runtime.Module.Version)
	assert.True(t, runtime.Module.Autostart)
	assert.Equal(t, []string{"--durable"}, runtime.Args)
	assert.Equal(t, "true", runtime.Env["DURABLE"])
	assert.Equal(t, secret, runtime.Env["TOKEN"])

	require.NoError(t, reloaded.RemoveModule("durable"))
	afterRemoval, err := config.LoadFromFile(path)
	require.NoError(t, err)
	_, ok = afterRemoval.ResolveModule("durable")
	assert.False(t, ok)
	secretRaw, err := os.ReadFile(filepath.Join(dir, "dexus.secrets.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(secretRaw), secret)
}

func TestLaunchProfileRejectsReservedAndAmbiguousEnvironmentKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dexus.yml")
	cfg, err := config.LoadFromFile(path)
	require.NoError(t, err)
	require.NoError(t, cfg.AddModule(config.Module{Name: "alpha", Command: "alpha.exe"}))

	err = cfg.UpdateModuleRuntime("alpha", config.ModuleRuntimeUpdate{
		Command: "alpha.exe",
		Env:     map[string]string{"PORT": "9999"},
	})
	assert.ErrorContains(t, err, "PORT is managed by Dexus")

	secret := "hidden"
	err = cfg.UpdateModuleRuntime("alpha", config.ModuleRuntimeUpdate{
		Command: "alpha.exe",
		Env:     map[string]string{"API_TOKEN": "visible"},
		SecretEnv: map[string]*string{
			"api_token": &secret,
		},
	})
	assert.True(t, strings.Contains(err.Error(), "duplicated"), err)
}

func TestServerConfig(t *testing.T) {
	t.Run("ServerConfig struct initialization", func(t *testing.T) {
		cfg := config.ServerConfig{
			Port: 9999,
		}
		assert.Equal(t, 9999, cfg.Port)
	})
}

func TestConfig(t *testing.T) {
	t.Run("Config struct initialization", func(t *testing.T) {
		cfg := &config.Config{
			Server: config.ServerConfig{
				Port: 8080,
			},
		}
		assert.Equal(t, 8080, cfg.Server.Port)
	})
}
