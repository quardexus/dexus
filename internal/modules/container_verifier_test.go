// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package modules

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quardexus/dexus/dockerclient"
	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/tests/freeports"
)

func containerVerifierManager(t *testing.T) *Manager {
	t.Helper()
	root := t.TempDir()
	app := filepath.Join(root, "demo")
	if err := os.MkdirAll(app, 0700); err != nil {
		t.Fatal(err)
	}
	env := dockerclient.Environment{Executable: filepath.Join(root, "docker.exe"), SHA256: strings.Repeat("d", 64),
		Endpoint: "npipe:////./pipe/verifier-test", DaemonID: "verifier-test", Version: "1.0", OS: "linux", Arch: "amd64", Status: "ready"}
	spec := &dockerclient.ModuleSpec{Environment: env, ArchivePath: filepath.Join(app, "image.tar"), ArchiveSHA256: strings.Repeat("c", 64),
		ImageID: "sha256:" + strings.Repeat("b", 64), Target: "docker-linux-amd64", Port: 8080, Args: []string{}}
	start, end := freeports.Range(t, 11)
	cfg := &config.Config{
		Server: config.ServerConfig{InternalStart: start, InternalEnd: end, ModuleLeaseDir: filepath.Join(root, "leases")},
		Modules: []config.Module{{Name: "demo", Command: "container", WorkDir: app,
			RuntimePolicy: &config.RuntimePolicy{ReadinessKind: "http", ReadinessPath: "/health", ReadinessTimeoutMS: 5000, AppDir: app, Container: spec}}},
	}
	return NewManager(cfg)
}

func finishedContainerStart(t *testing.T, manager *Manager) (*ModuleInstance, ModuleStatus, string) {
	t.Helper()
	manager.mu.RLock()
	instance := manager.modules["demo"]
	manager.mu.RUnlock()
	if instance == nil {
		t.Fatal("container start left no instance")
	}
	select {
	case <-instance.done:
	case <-time.After(10 * time.Second):
		t.Fatal("container start did not finish")
	}
	manager.mu.RLock()
	defer manager.mu.RUnlock()
	return instance, instance.Status, instance.LastError
}

// Without a host verifier a container module refuses to start before
// any receipt or Docker call.
func TestContainerStartWithoutHostArchiveVerifierFails(t *testing.T) {
	manager := containerVerifierManager(t)
	if err := manager.StartModule("demo"); err != nil {
		t.Fatal(err)
	}
	_, status, lastError := finishedContainerStart(t, manager)
	if status != StatusError || !strings.Contains(lastError, "container_archive_verifier_missing") {
		t.Fatalf("start without a verifier ended as %q (%q)", status, lastError)
	}
}

// The host's verifier is captured for each start, like the launch validator,
// so a later SetContainerArchiveVerifier does not change a start in flight.
func TestContainerStartCapturesHostArchiveVerifier(t *testing.T) {
	manager := containerVerifierManager(t)
	marker := 0
	manager.SetContainerArchiveVerifier(func(context.Context, io.Reader, string, string) error { marker = 1; return nil })
	// Stop the start before it reaches Docker; only the capture is under test.
	manager.SetLaunchValidator(func(string) error { return errors.New("stop before Docker") })
	if err := manager.StartModule("demo"); err != nil {
		t.Fatal(err)
	}
	manager.SetContainerArchiveVerifier(nil)

	instance, status, lastError := finishedContainerStart(t, manager)
	if instance.archiveVerifier == nil {
		t.Fatal("container start did not capture the host archive verifier")
	}
	if err := instance.archiveVerifier(context.Background(), nil, "", ""); err != nil || marker != 1 {
		t.Fatal("captured verifier is not the one the host installed")
	}
	if status != StatusError || lastError != "stop before Docker" {
		t.Fatalf("start ended as %q (%q)", status, lastError)
	}
}
