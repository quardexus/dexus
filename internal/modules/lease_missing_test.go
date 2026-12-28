// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/quardexus/dexus/internal/config"
)

func requireSameLease(t *testing.T, path, root string, change func() error) {
	t.Helper()
	before, err := resolveModuleLeaseSpec("demo", path, root)
	if err != nil {
		t.Fatalf("lease of the existing folder: %v", err)
	}
	if err := change(); err != nil {
		t.Fatal(err)
	}
	after, err := resolveModuleLeaseSpec("demo", path, root)
	if err != nil {
		t.Fatalf("lease of the missing folder: %v", err)
	}
	if after != before {
		t.Fatalf("the missing folder has another lease:\n got %+v\nwant %+v", after, before)
	}
}

// Another engine may still run the module, so its lease must stay the same.
func TestMissingModuleFolderKeepsItsLease(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("configured=%v", configured), func(t *testing.T) {
			base := t.TempDir()
			work := filepath.Join(base, "apps", "demo", "work")
			root := ""
			if configured {
				root = filepath.Join(base, "runtime", "locks")
			}
			if err := os.MkdirAll(work, 0o700); err != nil {
				t.Fatal(err)
			}
			held, err := acquireModuleLease("demo", work, root)
			if err != nil {
				t.Fatal(err)
			}
			requireSameLease(t, work, root, func() error { return os.Remove(work) })
			if _, err := acquireModuleLease("demo", work, root); !errors.Is(err, ErrModuleLeaseHeld) {
				t.Fatalf("lease held by another engine: %v", err)
			}
			if err := held.Close(); err != nil {
				t.Fatal(err)
			}
			lease, err := acquireModuleLease("demo", work, root)
			if err != nil {
				t.Fatal(err)
			}
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(work, 0o700); err != nil {
				t.Fatal(err)
			}
			requireSameLease(t, work, root, func() error { return os.RemoveAll(filepath.Join(base, "apps")) })
		})
	}
}

func TestMissingModuleFolderBehindALinkKeepsItsLease(t *testing.T) {
	base := t.TempDir()
	apps := filepath.Join(base, "target", "apps")
	if err := os.MkdirAll(filepath.Join(apps, "demo"), 0o700); err != nil {
		t.Fatal(err)
	}
	parent, direct := filepath.Join(base, "parent"), filepath.Join(base, "links", "direct")
	if err := os.Mkdir(filepath.Dir(direct), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(apps, parent); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join("..", "parent", "demo"), direct); err != nil {
		t.Fatal(err)
	}
	remove := func() error { return os.Remove(filepath.Join(apps, "demo")) }
	requireSameLease(t, filepath.Join(parent, "demo"), "", remove)
	if err := os.Mkdir(filepath.Join(apps, "demo"), 0o700); err != nil {
		t.Fatal(err)
	}
	requireSameLease(t, direct, "", remove)
	want, err := resolveModuleLeaseSpec("demo", filepath.Join(apps, "demo"), "")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolveModuleLeaseSpec("demo", direct, ""); err != nil || got != want {
		t.Fatalf("a link to the missing folder has another lease: %+v, %v; want %+v", got, err, want)
	}
}

// Only a start needs the folder; removing or replacing the module does not.
func TestModuleWithoutItsFolderCanBeRemovedButNotStarted(t *testing.T) {
	for name, change := range map[string]func(*config.Module){
		"native":   func(module *config.Module) { module.Command = "demo.exe" },
		"web only": func(*config.Module) {},
		"structured": func(module *config.Module) {
			module.Command = "demo.exe"
			module.RuntimePolicy = &config.RuntimePolicy{AppDir: module.WorkDir, ReadinessKind: "process", ReadinessTimeoutMS: 1000}
		},
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			module := config.Module{Name: "demo", WorkDir: filepath.Join(base, "apps", "demo")}
			change(&module)
			cfg := &config.Config{Server: config.ServerConfig{ModuleLeaseDir: filepath.Join(base, "locks")}, Modules: []config.Module{module}}
			m, other := NewManager(cfg), NewManager(cfg)
			m.SetLaunchValidator(func(string) error { t.Error("the start got as far as the launch validator"); return nil })

			if err := m.StartModule("demo"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("start without the folder: %v", err)
			}
			if left := m.ListModules(); len(left) != 0 {
				t.Fatalf("the refused start left %v", left)
			}
			lease, err := m.AcquireModuleRemovalLease("demo")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := other.AcquireModuleRemovalLease("demo"); !errors.Is(err, ErrModuleLeaseHeld) {
				t.Fatalf("second removal at the same time: %v", err)
			}
			if pending, err := m.ModuleContainerDataPending("demo"); err != nil || pending {
				t.Fatalf("container data = %v, %v", pending, err)
			}
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(base, "apps")); !os.IsNotExist(err) {
				t.Fatalf("the removal lease created the module folder: %v", err)
			}
		})
	}
}
