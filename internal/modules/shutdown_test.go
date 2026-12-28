// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/tests/freeports"
)

// A module start can take seconds on a slow or loaded machine: the antivirus scans every fresh executable.
const startTimeout = 3 * time.Minute

const shutdownHelperEnv = "GO_WANT_DEXUS_SHUTDOWN_HELPER"

// shutdownManager configures the module "demo" and, for autostart, "later".
func shutdownManager(t *testing.T, native bool) *Manager {
	t.Helper()
	root := t.TempDir()
	module := config.Module{Name: "demo", WorkDir: root, Autostart: true}
	if native {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		module.Command = self
		module.CommandArgs = []string{self, "-test.run=^TestShutdownHelper$"}
	}
	later := config.Module{Name: "later", WorkDir: root, Autostart: true}
	start, end := freeports.Range(t, 11)
	m := NewManager(&config.Config{
		Server:  config.ServerConfig{InternalStart: start, InternalEnd: end, ModuleLeaseDir: filepath.Join(root, "leases")},
		Modules: []config.Module{module, later},
	})
	m.SetHostEnv(func(string, uint64) map[string]string { return map[string]string{shutdownHelperEnv: "1"} })
	return m
}

func TestShutdownHelper(t *testing.T) {
	if os.Getenv(shutdownHelperEnv) == "1" {
		_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.NotFoundHandler())
	}
}

// gate holds a host callback until the test opens it.
type gate struct {
	entered, opened chan struct{}
	once            sync.Once
}

func newGate() *gate { return &gate{entered: make(chan struct{}), opened: make(chan struct{})} }

func (g *gate) pass() {
	g.once.Do(func() { close(g.entered) })
	<-g.opened
}

// begin runs f and returns a channel with its result.
func begin(f func() error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- f() }()
	return result
}

func beginShutdown(m *Manager) <-chan error {
	return begin(func() error { m.Shutdown(); return nil })
}

func await(t *testing.T, what string, result <-chan error, limit time.Duration) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(limit):
		t.Fatalf("%s did not finish within %v", what, limit)
		return nil
	}
}

func awaitClosing(t *testing.T, m *Manager) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		m.mu.RLock()
		closing := m.closing
		m.mu.RUnlock()
		if closing {
			return
		}
	}
	t.Fatal("shutdown did not begin")
}

// requireNothingLeft waits until no module record is left and the lease is free.
func requireNothingLeft(t *testing.T, m *Manager) {
	t.Helper()
	var left map[string]ModuleSnapshot
	var lease io.Closer
	err := errors.New("not tried")
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		left = m.ListModules()
		if lease, err = m.AcquireModuleRemovalLease("demo"); err == nil {
			_ = lease.Close()
			if len(left) == 0 {
				return
			}
		}
	}
	t.Fatalf("left behind: modules %v, lease error %v", left, err)
}

func TestShutdownRefusesLaterStarts(t *testing.T) {
	for _, native := range []bool{false, true} {
		m := shutdownManager(t, native)
		if err := m.StartModule("demo"); err != nil {
			t.Fatal(err)
		}
		m.Shutdown()
		requireNothingLeft(t, m)
		m.SetLaunchValidator(func(name string) error {
			t.Errorf("%s reached the launch validator after the shutdown", name)
			return nil
		})
		if err := m.StartModule("demo"); !errors.Is(err, ErrShuttingDown) {
			t.Fatalf("start after the shutdown: %v", err)
		}
		m.StartAutoStartModules()
		requireNothingLeft(t, m)
	}
}

// Whatever the validator answers, no module is left and autostart does not go on.
func TestShutdownEndsAStartInProgress(t *testing.T) {
	refused := errors.New("package check failed")
	for name, tc := range map[string]struct {
		native  bool
		verdict error
		want    error
	}{
		"web accepted":    {want: ErrShuttingDown},
		"web refused":     {verdict: refused, want: refused},
		"native accepted": {native: true},
		"native refused":  {native: true, verdict: refused},
	} {
		t.Run(name, func(t *testing.T) {
			m := shutdownManager(t, tc.native)
			check := newGate()
			m.SetLaunchValidator(func(module string) error {
				if module != "demo" {
					t.Errorf("%s reached the launch validator", module)
				}
				check.pass()
				return tc.verdict
			})
			start := begin(func() error { return m.StartModule("demo") })
			<-check.entered
			shutdown := beginShutdown(m)
			awaitClosing(t, m)
			autostart := begin(func() error { m.StartAutoStartModules(); return nil })
			close(check.opened)
			if err := await(t, "start", start, 4*moduleStopTimeout); !errors.Is(err, tc.want) {
				t.Fatalf("start ended with %v, want %v", err, tc.want)
			}
			await(t, "shutdown", shutdown, 4*moduleStopTimeout)
			await(t, "autostart", autostart, 4*moduleStopTimeout)
			requireNothingLeft(t, m)
		})
	}
}

// A callback that answers only after the shutdown must not leave a module either.
func TestShutdownDoesNotWaitForeverForAStuckStart(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"web", "native", "native restart after an error"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := shutdownManager(t, name != "web")
			callback := newGate()
			if name == "native restart after an error" {
				m.SetLaunchValidator(func(string) error { return errors.New("first start fails") })
				if err := m.StartModule("demo"); err != nil {
					t.Fatal(err)
				}
				m.mu.RLock()
				failed := m.modules["demo"]
				m.mu.RUnlock()
				<-failed.done
				m.SetHostEnv(func(string, uint64) map[string]string { callback.pass(); return nil })
			} else {
				m.SetLaunchValidator(func(string) error { callback.pass(); return nil })
			}
			start := begin(func() error { return m.StartModule("demo") })
			<-callback.entered

			await(t, "shutdown with a stuck start", beginShutdown(m), 4*moduleStopTimeout)
			if err := await(t, "start during a stuck start", begin(func() error { return m.StartModule("demo") }), moduleStopTimeout); !errors.Is(err, ErrShuttingDown) {
				t.Fatalf("start after the shutdown: %v", err)
			}
			close(callback.opened)
			if err := await(t, "stuck start", start, 4*moduleStopTimeout); err != nil && !errors.Is(err, ErrShuttingDown) {
				t.Fatal(err)
			}
			if name == "native restart after an error" {
				m.Shutdown() // clears the record of the first start
			}
			requireNothingLeft(t, m)
		})
	}
}

func TestParallelAndRepeatedShutdownsWaitForTheModule(t *testing.T) {
	m := shutdownManager(t, true)
	if err := m.StartModule("demo"); err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	instance := m.modules["demo"]
	m.mu.RUnlock()
	for deadline := time.Now().Add(startTimeout); ; time.Sleep(20 * time.Millisecond) {
		if status, err := m.GetModuleStatus("demo"); err != nil || status.Status == StatusError {
			t.Fatalf("the module did not start: %+v, %v", status, err)
		} else if status.Status == StatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the module did not become ready")
		}
	}

	var shutdowns []<-chan error
	for range 3 {
		shutdowns = append(shutdowns, begin(func() error {
			m.Shutdown()
			select {
			case <-instance.done:
				return nil
			default:
				return errors.New("returned while the module still ran")
			}
		}))
	}
	for _, shutdown := range shutdowns {
		if err := await(t, "parallel shutdown", shutdown, 4*moduleStopTimeout); err != nil {
			t.Fatal(err)
		}
	}
	requireNothingLeft(t, m)
	await(t, "repeated shutdown", beginShutdown(m), moduleStopTimeout)
}

// An unknown outcome in Docker would keep the module's lease.
func TestStoppedContainerStartDoesNotReachDocker(t *testing.T) {
	m := containerVerifierManager(t)
	m.SetContainerArchiveVerifier(func(context.Context, io.Reader, string, string) error { return nil })
	check := newGate()
	m.SetLaunchValidator(func(string) error { check.pass(); return nil })
	if err := m.StartModule("demo"); err != nil {
		t.Fatal(err)
	}
	<-check.entered
	m.mu.RLock()
	instance := m.modules["demo"]
	m.mu.RUnlock()
	shutdown := beginShutdown(m)
	<-instance.ctx.Done()
	close(check.opened)
	await(t, "shutdown", shutdown, 4*moduleStopTimeout)
	requireNothingLeft(t, m)
	if _, err := os.Stat(filepath.Join(m.config.Server.ModuleLeaseDir, "containers")); !os.IsNotExist(err) {
		t.Fatalf("the stopped start wrote a container receipt: %v", err)
	}
}
