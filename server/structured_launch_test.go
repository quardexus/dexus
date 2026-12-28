// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package server_test

import (
	"github.com/quardexus/dexus/server"
	"github.com/stretchr/testify/require"
	"path/filepath"
	"testing"
)

// Public host bridge preserves exact package argv separately from user
// Args, including a full persistence/reload and clearing on a legacy upgrade.
func TestStructuredLaunchServerRoundTrip(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "dexus.yml")
	s, err := server.NewFromFile(path)
	require.NoError(t, err)
	argv := []string{filepath.Join(root, "runtime with space.exe"), "source with spaces.js", "Unicode 🌿", "", "$(literal)"}
	policy := &server.ModuleRuntimePolicy{ReadinessKind: "http", ReadinessPath: "/health", ReadinessTimeoutMS: 30000, AppDir: root, EnvRefs: map[string]string{"APP_HOME": "host.app_dir"}}
	require.NoError(t, s.RegisterModuleWithRuntimePolicy("demo", "1.0.0", argv[0], argv, root, false, true, nil, policy))
	s, err = server.NewFromFile(path)
	require.NoError(t, err)
	cfg, err := s.GetModuleConfig("demo")
	require.NoError(t, err)
	require.Equal(t, argv[0], cfg.Command)
	require.Equal(t, argv, cfg.CommandArgs)
	require.Equal(t, policy, cfg.RuntimePolicy)
	cfg.Args = []string{"user option"}
	require.NoError(t, s.SetModuleConfig("demo", *cfg))
	cfg.CommandArgs[1] = "mutated caller"
	policy.EnvRefs["APP_HOME"] = "invalid"
	cfg, err = s.GetModuleConfig("demo")
	require.NoError(t, err)
	require.Equal(t, argv, cfg.CommandArgs)
	require.Equal(t, []string{"user option"}, cfg.Args)
	cfg.CommandArgs = []string{}
	cfg.Command = "legacy command"
	cfg.RuntimePolicy = nil
	require.NoError(t, s.SetModuleConfig("demo", *cfg))
	s, err = server.NewFromFile(path)
	require.NoError(t, err)
	cfg, err = s.GetModuleConfig("demo")
	require.NoError(t, err)
	require.Empty(t, cfg.CommandArgs)
	require.Nil(t, cfg.RuntimePolicy)
	require.Error(t, s.RegisterModuleWithLaunch("wrong", "1.0.0", "one", []string{"two"}, root, false, true, nil))
}
