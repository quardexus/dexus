// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package modules

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quardexus/dexus/dockerclient"
	"github.com/quardexus/dexus/internal/config"
)

func TestModuleContainerDataPendingUsesPackageScopeAfterNativeRebind(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("configured=%v", configured), func(t *testing.T) {
			root := t.TempDir()
			app := filepath.Join(root, "demo")
			cwd := filepath.Join(app, "work")
			if err := os.MkdirAll(cwd, 0700); err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Modules: []config.Module{{Name: "demo", WorkDir: cwd, RuntimePolicy: &config.RuntimePolicy{AppDir: app, Container: &dockerclient.ModuleSpec{}}}}}
			if configured {
				cfg.Server.ModuleLeaseDir = filepath.Join(root, "owned-leases")
			}
			manager := NewManager(cfg)
			if pending, err := manager.ModuleContainerDataPending("demo"); err != nil || pending {
				t.Fatalf("new module has pending data: pending=%v err=%v", pending, err)
			}
			lease, err := resolveModuleLeaseSpec("demo", app, cfg.Server.ModuleLeaseDir)
			if err != nil {
				t.Fatal(err)
			}
			scope := filepath.Dir(lease.primaryPath)
			hash := func(value string) string { sum := sha256.Sum256([]byte(value)); return fmt.Sprintf("%x", sum[:16]) }
			identity := hash(scope + "\x00demo")
			path := filepath.Join(scope, "containers", "docker-"+identity+".json")
			record := map[string]any{"schema": 1, "Owner": hash(scope), "Module": "demo", "Name": "mdx-" + identity,
				"Instance": strings.Repeat("a", 32), "ImageID": "sha256:" + strings.Repeat("b", 64), "ArchiveSHA256": strings.Repeat("c", 64),
				"DaemonID": "offline", "Endpoint": "unix:///offline.sock", "Status": "absent", "Volume": ""}
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if pending, err := manager.ModuleContainerDataPending("demo"); err != nil || !pending {
				t.Fatalf("current Docker receipt absent: pending=%v err=%v", pending, err)
			}
			// The same installed origin switches to a native process with nested
			// CWD. Its previous Docker receipt must still prevent delete_data.
			cfg.Modules[0].RuntimePolicy.Container = nil
			if pending, err := manager.ModuleContainerDataPending("demo"); err != nil || !pending {
				t.Fatalf("native rebind lost Docker history: pending=%v err=%v", pending, err)
			}
			if _, err := manager.ModuleContainerDataPending("missing"); err == nil {
				t.Fatal("unknown module accepted")
			}
		})
	}
}
