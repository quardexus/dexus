// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func startDemo(t *testing.T, c *Client, s ModuleSpec, scope string) *ModuleHandle {
	t.Helper()
	h, err := c.StartModule(context.Background(), s, "demo", scope, filepath.Join(scope, "containers"), 34100, "token")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func stopDemo(t *testing.T, h *ModuleHandle) {
	t.Helper()
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The name of the volume comes from the path of the installation, which changes
// with a move, a new drive letter or another spelling. The data stay.
func TestContainerDataStayAfterTheInstallationMoved(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	first := filepath.Join(root, "first")
	h := startDemo(t, c, s, first)
	volume := h.record.Volume
	stopDemo(t, h)
	moved := filepath.Join(root, "Moved")
	if err := os.Rename(first, moved); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{moved, moved, filepath.Join(root, "moved", ".", "..", "Moved") + string(filepath.Separator)} {
		h := startDemo(t, c, s, scope)
		if h.record.Volume != volume || len(f.volumes) != 1 {
			t.Fatalf("%s: started with the volume %s of %v, not with %s", scope, h.record.Volume, f.volumes, volume)
		}
		stopDemo(t, h)
	}
	// Another app and another publisher never get it.
	other := s
	other.DataIdentity = strings.Repeat("b", 32)
	h = startDemo(t, c, other, moved)
	if h.record.Volume == volume {
		t.Fatal("another origin got the data")
	}
	stopDemo(t, h)
}

// A copy of the installation has the receipts too. While one of the two runs the
// app, the other one must not write into the same data.
func TestContainerDataAreNotSharedWithARunningCopy(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	stopDemo(t, startDemo(t, c, s, root))
	f.volumeUser = "mdx-of-the-copy"
	_, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "containers"), 34100, "token")
	var failure *Failure
	if !errors.As(err, &failure) || failure.Code != "container_data_in_use" || !strings.Contains(failure.Message, f.volumeUser) {
		t.Fatalf("start next to a running copy: %v", err)
	}
	if f.state != nil {
		t.Fatal("a container was created")
	}
	f.volumeUser = ""
	stopDemo(t, startDemo(t, c, s, root))
}

// After Docker was reset or another context was selected, the receipt names a
// daemon that is gone. That must not keep the app from starting.
func TestContainerStartsOnAnotherDaemon(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	startDemo(t, c, s, root) // still running when Docker is reset
	fresh := &fakeDaemon{environment: f.environment, noImage: true}
	fresh.environment.DaemonID, fresh.environment.Endpoint = "after-the-reset", "npipe:////./pipe/other-context"
	c.Environment, s.Environment, c.run = fresh.environment, fresh.environment, fresh.run
	h := startDemo(t, c, s, root)
	if h.record.DaemonID != "after-the-reset" || fresh.state == nil || len(fresh.volumes) != 1 {
		t.Fatalf("started as %+v", h.record)
	}
	stopDemo(t, h)
	// Back on the first one: what was left there is ours and goes first.
	c.Environment, s.Environment, c.run = f.environment, f.environment, f.run
	left := f.state.Config.Labels[instanceLabel]
	h = startDemo(t, c, s, root)
	if f.state.Config.Labels[instanceLabel] == left {
		t.Fatal("the old container was taken for the new one")
	}
	stopDemo(t, h)
}

func TestContainerOfSomebodyElseUnderOurNameIsNotTouched(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	startDemo(t, c, s, root)
	f.state.Config.Labels[ownerLabel] = "somebody-else"
	before := len(f.calls)
	if _, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "containers"), 34100, "token"); err == nil {
		t.Fatal("started over a foreign container")
	}
	for _, call := range f.calls[before:] {
		if len(call) > 1 && slices.Contains([]string{"stop", "rm", "create"}, call[1]) {
			t.Fatalf("a foreign container was touched: %v", call)
		}
	}
}

// The archive is read only for an image Docker does not have yet, and no start
// leaves its copy behind.
func TestImageArchiveIsReadOnlyWhenNeeded(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	journal := filepath.Join(root, "containers")
	if err := os.MkdirAll(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	identity := shortHash(root + "\x00demo")
	long := time.Now().Add(-48 * time.Hour)
	for name, old := range map[string]bool{".image-" + identity + "-1.tar": false, ".image-2.tar": true, ".image-another-3.tar": false} {
		path := filepath.Join(journal, name)
		if err := os.WriteFile(path, []byte("left"), 0o600); err != nil {
			t.Fatal(err)
		}
		if old {
			if err := os.Chtimes(path, long, long); err != nil {
				t.Fatal(err)
			}
		}
	}
	verified := 0
	c.SetArchiveVerifier(func(context.Context, io.Reader, string, string) error { verified++; return nil })
	f.noImage = true
	stopDemo(t, startDemo(t, c, s, root))
	if err := os.Remove(s.ArchivePath); err != nil {
		t.Fatal(err)
	}
	stopDemo(t, startDemo(t, c, s, root))
	if verified != 1 {
		t.Fatalf("the archive was checked %d times", verified)
	}
	left, _ := filepath.Glob(filepath.Join(journal, ".image-*"))
	if len(left) != 1 || filepath.Base(left[0]) != ".image-another-3.tar" {
		t.Fatalf("copies of the archive left: %v", left)
	}
}

func TestImageOfThePreviousVersionIsRemovedAfterAStart(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	stopDemo(t, startDemo(t, c, s, root))
	previous := s.ImageID
	removed := func() (ids []string) {
		for _, call := range f.calls {
			if call[0] == "image" && call[1] == "rm" {
				ids = append(ids, call[2])
			}
		}
		return ids
	}
	stopDemo(t, startDemo(t, c, s, root))
	if ids := removed(); len(ids) != 0 {
		t.Fatalf("the image in use was removed: %v", ids)
	}
	s.ImageID = "sha256:" + strings.Repeat("e", 64)
	stopDemo(t, startDemo(t, c, s, root))
	if ids := removed(); !slices.Equal(ids, []string{previous}) {
		t.Fatalf("removed %v, not %s", ids, previous)
	}
}

func TestContainerWithoutGraceStillGetsTimeToFinish(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	stopDemo(t, startDemo(t, c, s, root))
	for _, call := range f.calls {
		if call[0] == "container" && call[1] == "stop" {
			if call[2] != "--time" || call[3] != "5" {
				t.Fatalf("stopped with %v", call)
			}
			return
		}
	}
	t.Fatal("not stopped")
}
