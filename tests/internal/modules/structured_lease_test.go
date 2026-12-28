// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package modules_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/modules"
	"github.com/stretchr/testify/require"
)

// A configured CWD below AppDir must not place an open .dexus-locks
// handle inside the package tree that the installation transaction renames.
func TestManager_StructuredLeaseSurvivesPackageRootSwap(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprint("configured=", configured), func(t *testing.T) {
			base := t.TempDir()
			appRoot := filepath.Join(base, "installed", "structured")
			work := filepath.Join(appRoot, "work")
			require.NoError(t, os.MkdirAll(work, 0700))
			cfg := setupTestConfig(t)
			cfg.Modules[0].WorkDir = work
			cfg.Modules[0].RuntimePolicy = &config.RuntimePolicy{AppDir: appRoot, ReadinessKind: "http", ReadinessPath: "/health", ReadinessTimeoutMS: startTimeout.Milliseconds()}
			if configured {
				cfg.Server.ModuleLeaseDir = filepath.Join(base, "runtime", "locks")
			}
			first, second := modules.NewManager(cfg), modules.NewManager(cfg)
			t.Cleanup(first.Shutdown)
			t.Cleanup(second.Shutdown)
			require.NoError(t, first.StartModule("test-module"))
			require.Eventually(t, func() bool {
				s, err := first.GetModuleStatus("test-module")
				return err == nil && s.Status == modules.StatusRunning
			}, startTimeout, 20*time.Millisecond)
			require.NoDirExists(t, filepath.Join(appRoot, ".dexus-locks"))
			_, err := second.AcquireModuleRemovalLease("test-module")
			require.ErrorIs(t, err, modules.ErrModuleLeaseHeld)
			require.NoError(t, first.StopModule("test-module"))
			lease, err := second.AcquireModuleRemovalLease("test-module")
			require.NoError(t, err)
			defer lease.Close()
			require.ErrorIs(t, first.StartModule("test-module"), modules.ErrModuleLeaseHeld)
			require.NoDirExists(t, filepath.Join(appRoot, ".dexus-locks"))
			backup := appRoot + "-backup"
			require.NoError(t, os.Rename(appRoot, backup), "held removal lease must not lock the renamed package tree")
			require.NoError(t, os.Rename(backup, appRoot))
			require.NoError(t, lease.Close())
		})
	}
}

func TestManager_LegacyLeaseRetainsWorkDirectoryIdentity(t *testing.T) {
	base := t.TempDir()
	work := filepath.Join(base, "legacy", "work")
	require.NoError(t, os.MkdirAll(work, 0700))
	cfg := setupTestConfig(t)
	cfg.Modules[0].WorkDir = work
	cfg.Modules[0].RuntimePolicy = nil
	m := modules.NewManager(cfg)
	lease, err := m.AcquireModuleRemovalLease("test-module")
	require.NoError(t, err)
	defer lease.Close()
	require.DirExists(t, filepath.Join(filepath.Dir(work), ".dexus-locks"))
}
