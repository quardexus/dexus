// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package dockerclient

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// otherStore is a daemon that names images by their manifest, as the containerd
// image store does, while the package carries the name of the classic one.
type otherStore struct {
	*fakeDaemon
	id     string
	layers []string
	loads  int
}

func (o *otherStore) run(ctx context.Context, exe string, args []string) (Result, error) {
	if command := strings.Join(args[2:min(len(args), 4)], " "); command == "image load" {
		o.loads++
		return Result{Stdout: []byte("Loaded image ID: " + o.id + "\n")}, nil
	} else if command == "image inspect" {
		if o.loads == 0 || args[4] != o.id {
			return Result{}, errors.New("no such image")
		}
		image := Image{ID: o.id, OS: "linux", Arch: "amd64"}
		image.RootFS.Layers = o.layers
		return jsonResult([]Image{image}), nil
	}
	return o.fakeDaemon.run(ctx, exe, args)
}

func TestImageIsFoundUnderTheNameOfAnotherStore(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	layer := "sha256:" + testDigest(make([]byte, 1024))
	o := &otherStore{fakeDaemon: f, id: "sha256:" + strings.Repeat("d", 64), layers: []string{"sha256:" + strings.Repeat("e", 64)}}
	c.run = o.run
	journal := filepath.Join(root, "journal")
	if _, err := c.StartModule(context.Background(), s, "demo", root, journal, 34100, "token"); err == nil {
		t.Fatal("an image with other layers was taken for the one of the package")
	}
	o.layers, o.loads = []string{layer}, 0
	for range 2 {
		h, err := c.StartModule(context.Background(), s, "demo", root, journal, 34100, "token")
		if err != nil {
			t.Fatal(err)
		}
		if f.state == nil || f.state.Image != o.id || h.record.ImageID != o.id {
			t.Fatalf("the container runs %+v, the receipt names %s", f.state, h.record.ImageID)
		}
		if err := h.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if o.loads != 1 {
		t.Fatalf("the archive was loaded %d times", o.loads)
	}
	f.calls = nil
	c.ForgetModuleImage(context.Background(), journal, "demo", s.ImageID)
	if !slices.ContainsFunc(f.calls, func(a []string) bool { return a[0] == "image" && a[1] == "rm" && a[2] == o.id }) {
		t.Fatalf("the image of a removed app stays: %v", f.calls)
	}
}

// On Linux everybody can read the arguments of a process.
func TestTokensAreNotOnTheCommandLine(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	var given []string
	c.run = func(ctx context.Context, exe string, args []string) (Result, error) {
		if extra, ok := ctx.Value(environmentOnly{}).([]string); ok {
			given = append(given, extra...)
		}
		return f.run(ctx, exe, args)
	}
	host := map[string]string{"MULTIDEX_APP_TOKEN": "app-secret", "MULTIDEX_BUS_TOKEN": "bus-secret", "MULTIDEX_APP_NAME": "demo"}
	if _, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "init-secret", host); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.calls {
		if text := strings.Join(call, " "); strings.Contains(text, "secret") {
			t.Fatalf("a token is an argument: %s", text)
		} else if call[1] == "create" && call[0] == "container" && (!strings.Contains(text, "--env DEXUS_INIT_TOKEN ") || !strings.Contains(text, "--env MULTIDEX_APP_TOKEN ")) {
			t.Fatalf("the container does not get its tokens: %s", text)
		}
	}
	for _, want := range []string{"DEXUS_INIT_TOKEN=init-secret", "MULTIDEX_APP_TOKEN=app-secret", "MULTIDEX_BUS_TOKEN=bus-secret"} {
		if !slices.Contains(given, want) {
			t.Fatalf("%s is not in the environment: %v", want, given)
		}
	}
}

// The check after the start does not live on the time the start has used up.
func TestContainerMayTakeLongToStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, f, s, root := moduleFixture(t)
		c.run = func(ctx context.Context, exe string, args []string) (Result, error) {
			if err := ctx.Err(); err != nil {
				return Result{}, err
			}
			if strings.Join(args[2:min(len(args), 4)], " ") == "container start" {
				time.Sleep(40 * time.Second)
			}
			return f.run(ctx, exe, args)
		}
		h, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
		if err != nil || f.state == nil || !f.state.State.Running {
			t.Fatalf("a slow start counts as a failure: %v", err)
		}
		if err := h.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}
