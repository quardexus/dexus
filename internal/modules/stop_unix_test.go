//go:build !windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/tests/freeports"
)

// A module that saves its work on SIGTERM gets the time to do it, one that
// ignores the signal is killed.
func TestStopLetsAModuleSaveItsWork(t *testing.T) {
	for name, script := range map[string]string{
		"saves":   `trap 'sleep 0.3; echo saved > state; exit 0' TERM; echo ready > ready; while :; do sleep 0.05; done`,
		"ignores": `trap '' TERM; echo ready > ready; while :; do sleep 0.05; done`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			start, end := freeports.Range(t, 5)
			m := NewManager(&config.Config{Server: config.ServerConfig{InternalStart: start, InternalEnd: end},
				Modules: []config.Module{{Name: "demo", Command: "/bin/sh", CommandArgs: []string{"/bin/sh", "-c", script}, WorkDir: dir}}})
			if err := m.StartModule("demo"); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(startTimeout); ; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the module did not start")
				}
			}
			begun := time.Now()
			if err := m.StopModule("demo"); err != nil {
				t.Fatal(err)
			}
			took := time.Since(begun)
			_, err := os.Stat(filepath.Join(dir, "state"))
			if name == "saves" && (err != nil || took > moduleOutputTimeout) || name == "ignores" && (took < moduleOutputTimeout/2 || took > moduleStopTimeout) {
				t.Fatalf("stopped after %s, its work: %v", took, err)
			}
		})
	}
}

// The folder beside a module of the system belongs to root. The lock then lies
// beside the configuration, and still keeps a second start away.
func TestModuleBesideAForeignFolderStarts(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write everywhere")
	}
	base := t.TempDir()
	system, app := filepath.Join(base, "opt"), filepath.Join(base, "opt", "shop")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(system, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(system, 0o755) })
	path := filepath.Join(base, "dexus.yml")
	if err := os.WriteFile(path, []byte("modules:\n  - {name: demo, command: '', workdir: "+app+"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := func() (*Manager, error) {
		cfg, err := config.LoadFromFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := NewManager(cfg)
		t.Cleanup(m.Shutdown)
		return m, m.StartModule("demo")
	}
	first, err := start()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := start(); !errors.Is(err, ErrModuleLeaseHeld) {
		t.Fatalf("a second Dexus started it too: %v", err)
	}
	if err := first.StopModule("demo"); err != nil {
		t.Fatal(err)
	}
}
