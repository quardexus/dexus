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

func TestSessionArgsFollowProfileArgsAndAreNeverPersisted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dexus.yml")
	cfg, err := config.LoadFromFile(path)
	require.NoError(t, err)
	require.NoError(t, cfg.AddModule(config.Module{Name: "alpha", Command: "alpha.exe", Version: "1.0.0"}))
	require.NoError(t, cfg.UpdateModuleRuntime("alpha", config.ModuleRuntimeUpdate{
		Command: "alpha.exe", Version: "1.0.0",
		Args: []string{"--db-type", "mysql"},
	}))

	require.NoError(t, cfg.SetSessionArgs("alpha", []string{"--db-type", "sqlite"}))

	// Session args come after the profile so a repeated flag resolves to the
	// command-line value under last-occurrence-wins parsing.
	alpha, ok := cfg.ResolveModule("alpha")
	require.True(t, ok)
	assert.Equal(t, []string{"--db-type", "mysql", "--db-type", "sqlite"}, alpha.Args)

	// The editable settings view exposes only the persisted profile.
	settings, ok := cfg.GetModuleSettings("alpha")
	require.True(t, ok)
	assert.Equal(t, []string{"--db-type", "mysql"}, settings.Args)

	yamlBytes, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(yamlBytes), "sqlite")

	reloaded, err := config.LoadFromFile(path)
	require.NoError(t, err)
	alpha, ok = reloaded.ResolveModule("alpha")
	require.True(t, ok)
	assert.Equal(t, []string{"--db-type", "mysql"}, alpha.Args)
}

func TestSessionArgsClearAndValidate(t *testing.T) {
	cfg, err := config.LoadFromFile(filepath.Join(t.TempDir(), "dexus.yml"))
	require.NoError(t, err)
	require.NoError(t, cfg.AddModule(config.Module{Name: "alpha", Command: "alpha.exe", Version: "1.0.0"}))

	require.NoError(t, cfg.SetSessionArgs("alpha", []string{"--verbose"}))
	require.NoError(t, cfg.SetSessionArgs("alpha", nil))
	alpha, ok := cfg.ResolveModule("alpha")
	require.True(t, ok)
	assert.Empty(t, alpha.Args)

	assert.Error(t, cfg.SetSessionArgs("alpha", []string{"bad\x00arg"}))
}

// After the removal another module can take the name.
func TestSessionArgsEndWithTheModule(t *testing.T) {
	cfg, err := config.LoadFromFile(filepath.Join(t.TempDir(), "dexus.yml"))
	require.NoError(t, err)
	args := func(name string) []string {
		resolved, ok := cfg.ResolveModule(name)
		require.True(t, ok)
		return resolved.Args
	}
	for _, name := range []string{"alpha", "beta"} {
		require.NoError(t, cfg.AddModule(config.Module{Name: name, Command: name + ".exe"}))
		require.NoError(t, cfg.SetSessionArgs(name, []string{"--token", name}))
	}

	require.Error(t, cfg.RemoveModule("missing"))
	require.Equal(t, []string{"--token", "alpha"}, args("alpha"))
	require.NoError(t, cfg.RemoveModule("alpha"))
	require.NoError(t, cfg.AddModule(config.Module{Name: "alpha", Command: "another.exe"}))
	assert.Empty(t, args("alpha"), "the new module got the arguments of the removed one")
	assert.Equal(t, []string{"--token", "beta"}, args("beta"))
}
