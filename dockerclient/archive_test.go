// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Dexus has no package format; the host's archive verifier is the
// only image check and Dexus refuses container modules without one.

func TestValidContainerDataPath(t *testing.T) {
	for _, tc := range []struct {
		target, value string
		ok            bool
	}{
		{"docker-linux-amd64", "", true},
		{"docker-linux-amd64", "/data", true},
		{"docker-linux-arm64", "/var/lib/app", true},
		{"docker-linux-amd64", "/", false},
		{"docker-linux-amd64", "data", false},
		{"docker-linux-amd64", "/data/", false},
		{"docker-linux-amd64", "/data/../host", false},
		{"docker-linux-amd64", "/data/./x", false},
		{"docker-linux-amd64", "/da:ta", false},
		{"docker-linux-amd64", "/data,ro", false},
		{"docker-linux-amd64", "/data\nx", false},
		{"docker-linux-amd64", "/" + strings.Repeat("a", 256), false},
		{"docker-windows-amd64", "C:/data", true},
		{"docker-windows-amd64", "c:/data", true},
		{"docker-windows-amd64", "/data", false},
		{"docker-windows-amd64", "D:/data", false},
		{"docker-windows-amd64", "C:/", false},
		{"docker-windows-amd64", `C:/data\x`, false},
		{"docker-windows-amd64", "C:/data/../x", false},
	} {
		if got := ValidContainerDataPath(tc.target, tc.value); got != tc.ok {
			t.Errorf("ValidContainerDataPath(%q, %q) = %v, want %v", tc.target, tc.value, got, tc.ok)
		}
	}
}

func TestStartModuleWithoutArchiveVerifierTouchesNothing(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	c.SetArchiveVerifier(nil)
	journal := filepath.Join(root, "journal")
	_, err := c.StartModule(context.Background(), s, "demo", root, journal, 34100, "token")
	var failure *Failure
	if !errors.As(err, &failure) || failure.Code != "container_archive_verifier_missing" {
		t.Fatalf("expected missing verifier failure, got %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("daemon was contacted: %v", f.calls)
	}
	if _, statErr := os.Stat(journal); !os.IsNotExist(statErr) {
		t.Fatalf("a receipt was written without a verifier: %v", statErr)
	}
}

func TestArchiveVerifierSeesExactSnapshotBeforeDaemon(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	f.noImage = true
	want, err := os.ReadFile(s.ArchivePath)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	c.SetArchiveVerifier(func(ctx context.Context, archive io.Reader, imageID, target string) error {
		calls++
		got, err := io.ReadAll(archive)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			t.Error("verifier did not receive the exact archive bytes")
		}
		if imageID != s.ImageID || target != s.Target {
			t.Errorf("verifier got identity %q/%q", imageID, target)
		}
		for _, call := range f.calls {
			if len(call) > 1 && (call[1] == "load" || call[1] == "create") {
				t.Errorf("daemon %v ran before the archive was verified", call)
			}
		}
		return nil
	})
	h, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(context.Background())
	if calls != 1 {
		t.Fatalf("verifier ran %d times", calls)
	}
}

func TestArchiveVerifierRefusalStopsBeforeLoad(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	f.noImage = true
	refused := errors.New("not a single docker-save image")
	c.SetArchiveVerifier(func(context.Context, io.Reader, string, string) error { return refused })
	_, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
	if !errors.Is(err, refused) {
		t.Fatalf("expected the verifier's refusal, got %v", err)
	}
	for _, call := range f.calls {
		if len(call) > 1 && (call[1] == "load" || call[1] == "create") {
			t.Fatalf("daemon %v ran after the archive was refused", call)
		}
	}
	if f.state != nil {
		t.Fatal("a container was created")
	}
}

func TestChangedArchiveIsRefusedBeforeVerifier(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	f.noImage = true
	called := false
	c.SetArchiveVerifier(func(context.Context, io.Reader, string, string) error { called = true; return nil })
	if err := os.WriteFile(s.ArchivePath, []byte("swapped after install"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
	if err == nil || !strings.Contains(err.Error(), "digest changed") {
		t.Fatalf("expected digest refusal, got %v", err)
	}
	if called {
		t.Fatal("verifier ran on bytes that do not match the contract digest")
	}
}
