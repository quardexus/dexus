// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testDigest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func testImageArchive(t *testing.T) ([]byte, string) {
	t.Helper()
	layer := make([]byte, 1024)
	config, _ := json.Marshal(map[string]any{"os": "linux", "architecture": "amd64", "rootfs": map[string]any{"diff_ids": []string{"sha256:" + testDigest(layer)}}})
	name := testDigest(config) + ".json"
	manifest, _ := json.Marshal([]map[string]any{{"Config": name, "RepoTags": []string{}, "Layers": []string{"layer.tar"}}})
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, file := range []struct {
		name string
		b    []byte
	}{{name, config}, {"layer.tar", layer}, {"manifest.json", manifest}} {
		if err := tw.WriteHeader(&tar.Header{Name: file.name, Mode: 0600, Size: int64(len(file.b))}); err != nil {
			t.Fatal(err)
		}
		tw.Write(file.b)
	}
	tw.Close()
	return b.Bytes(), "sha256:" + testDigest(config)
}

type fakeDaemon struct {
	environment                                 Environment
	state                                       *ContainerState
	volume                                      string
	volumeLabels                                map[string]string
	volumes                                     map[string]map[string]string
	calls                                       [][]string
	createLost, stopLost, removeLost, stopStuck bool
	cancelCreate                                context.CancelFunc
	imageVolumes                                map[string]json.RawMessage
	noImage                                     bool
	volumeUser                                  string
}

func jsonResult(v any) Result { b, _ := json.Marshal(v); return Result{Stdout: b} }
func (f *fakeDaemon) run(ctx context.Context, exe string, args []string) (Result, error) {
	if len(args) < 3 || args[0] != "--host" || args[1] != f.environment.Endpoint {
		return Result{}, errors.New("not pinned to local daemon")
	}
	a := append([]string{}, args[2:]...)
	f.calls = append(f.calls, a)
	if a[0] == "info" {
		return jsonResult(map[string]string{"ID": f.environment.DaemonID, "OSType": f.environment.OS, "Architecture": f.environment.Arch, "ServerVersion": f.environment.Version, "OSVersion": f.environment.OSVersion}), nil
	}
	if a[0] == "image" && (a[1] == "load" || a[1] == "rm") {
		f.noImage = a[1] == "rm"
		return Result{}, nil
	}
	if a[0] == "image" && a[1] == "inspect" {
		if f.noImage {
			return Result{}, errors.New("no such image")
		}
		image := Image{ID: a[2], OS: "linux", Arch: "amd64"}
		image.Config.Volumes = f.imageVolumes
		return jsonResult([]Image{image}), nil
	}
	if a[0] == "volume" {
		switch a[1] {
		case "ls":
			for name := range f.volumes {
				if strings.Contains(strings.Join(a, " "), "name=^"+name+"$") {
					return Result{Stdout: []byte(name)}, nil
				}
			}
			return Result{}, nil
		case "create":
			f.volume = a[len(a)-1]
			f.volumeLabels = labelsFromArgs(a)
			if f.volumes == nil {
				f.volumes = map[string]map[string]string{}
			}
			f.volumes[f.volume] = f.volumeLabels
			return Result{}, nil
		case "inspect":
			return jsonResult([]map[string]any{{"Name": a[2], "Labels": f.volumes[a[2]]}}), nil
		}
	}
	if a[0] == "container" {
		switch a[1] {
		case "ls":
			if strings.Contains(strings.Join(a, " "), "volume=") {
				return Result{Stdout: []byte(f.volumeUser)}, nil
			}
			if f.state == nil {
				return Result{}, nil
			}
			return Result{Stdout: []byte(f.state.ID)}, nil
		case "inspect":
			if f.state == nil {
				return Result{}, errors.New("missing")
			}
			return jsonResult([]ContainerState{*f.state}), nil
		case "create":
			s := &ContainerState{ID: strings.Repeat("a", 64), Image: a[len(a)-1]}
			s.Config.Labels = labelsFromArgs(a)
			f.state = s
			if f.cancelCreate != nil {
				f.cancelCreate()
			}
			if f.createLost {
				return Result{}, errors.New("lost create reply")
			}
			return Result{Stdout: []byte(s.ID)}, nil
		case "start":
			f.state.State.Running = true
			return Result{}, nil
		case "stop":
			if !f.stopStuck {
				f.state.State.Running = false
			}
			if f.stopLost || f.stopStuck {
				return Result{}, errors.New("lost stop reply")
			}
			return Result{}, nil
		case "rm":
			f.state = nil
			if f.removeLost {
				return Result{}, errors.New("lost remove reply")
			}
			return Result{}, nil
		}
	}
	return Result{}, errors.New("unexpected Docker operation")
}
func labelsFromArgs(a []string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(a); i++ {
		if a[i] == "--label" {
			k, v, _ := strings.Cut(a[i+1], "=")
			m[k] = v
		}
	}
	return m
}
func moduleFixture(t *testing.T) (*Client, *fakeDaemon, ModuleSpec, string) {
	t.Helper()
	root := t.TempDir()
	exe := filepath.Join(root, "docker.exe")
	os.WriteFile(exe, []byte("mock executable identity"), 0600)
	digest, _ := executableHash(exe)
	env := Environment{Executable: exe, SHA256: digest, Endpoint: "npipe:////./pipe/test-docker", DaemonID: "fixture-daemon", Version: "1.0", OS: "linux", Arch: "amd64", Status: "ready"}
	f := &fakeDaemon{environment: env}
	c, err := New(env)
	if err != nil {
		t.Fatal(err)
	}
	c.run = f.run
	c.SetArchiveVerifier(func(context.Context, io.Reader, string, string) error { return nil })
	image, id := testImageArchive(t)
	archive := filepath.Join(root, "image.tar")
	os.WriteFile(archive, image, 0600)
	s := ModuleSpec{Environment: env, ArchivePath: archive, ArchiveSHA256: testDigest(image), ImageID: id, Target: "docker-linux-amd64", Port: 8080, DataPath: "/data", DataIdentity: strings.Repeat("a", 32), Args: []string{}, GraceMS: 0}
	return c, f, s, root
}

// Daemon state is authoritative after lost mutation replies;
// stopping a module retains its own volume and never operates on other names.
func TestModuleContainerLifecycleRetainsVolumeAndReconcilesReplies(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	f.createLost, f.stopLost, f.removeLost = true, true, true
	h, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journals"), 34100, "init-token")
	if err != nil {
		t.Fatal(err)
	}
	if f.state == nil || !f.state.State.Running {
		t.Fatal("not running")
	}
	if err = h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.state != nil || f.volume == "" {
		t.Fatal("container not removed or volume lost")
	}
	r, err := readRecord(h.path)
	if err != nil || r.Status != "absent" {
		t.Fatalf("receipt %+v %v", r, err)
	}
	for _, a := range f.calls {
		if len(a) > 1 && a[0] == "volume" && a[1] == "rm" {
			t.Fatal("deleted data volume")
		}
		if a[0] == "container" && a[1] == "create" {
			joined := strings.Join(a, " ")
			if !strings.Contains(joined, "127.0.0.1:34100:8080/tcp") || strings.Contains(joined, "--privileged") {
				t.Fatalf("unsafe ingress %v", a)
			}
		}
	}
}
func TestModuleContainerCancelAndUnknownStop(t *testing.T) {
	t.Run("cancel create cleans exact owned container", func(t *testing.T) {
		c, f, s, root := moduleFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		f.cancelCreate = cancel
		h, err := c.StartModule(ctx, s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
		if !errors.Is(err, context.Canceled) || h == nil || f.state != nil {
			t.Fatalf("cancel cleanup %v %+v", err, f.state)
		}
	})
	t.Run("unknown stop retains receipt and container", func(t *testing.T) {
		c, f, s, root := moduleFixture(t)
		h, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
		if err != nil {
			t.Fatal(err)
		}
		f.stopStuck = true
		if err = h.Stop(context.Background()); err == nil {
			t.Fatal("invented successful stop")
		}
		r, _ := readRecord(h.path)
		if r.Status != "unknown" || f.state == nil {
			t.Fatal("unknown effect discarded")
		}
		f.stopStuck = false
		if err = h.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}
func TestModuleContainerOwnershipAndDaemonIdentity(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	h, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
	if err != nil {
		t.Fatal(err)
	}
	f.state.Config.Labels[instanceLabel] = "another-instance"
	before := len(f.calls)
	if err = h.Stop(context.Background()); err == nil {
		t.Fatal("touched foreign container")
	}
	for _, a := range f.calls[before:] {
		if a[0] == "container" && (a[1] == "stop" || a[1] == "rm") {
			t.Fatal("mutated foreign container")
		}
	}
	f.environment.DaemonID = "replacement"
	if _, err = c.Run(context.Background(), "build", "."); err == nil {
		t.Fatal("accepted changed daemon")
	}
	for _, a := range [][]string{{"system", "prune"}, {"context", "use", "other"}, {"daemon"}, {"volume", "rm", "user-volume"}} {
		if _, err = c.Run(context.Background(), a...); err == nil {
			t.Fatal("accepted out-of-scope command", a)
		}
	}
}

func TestModuleContainerRejectsUnownedImageVolumesBeforeCreate(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	f.imageVolumes = map[string]json.RawMessage{"/other": json.RawMessage(`{}`)}
	if _, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token"); err == nil {
		t.Fatal("anonymous image volume accepted")
	}
	if f.state != nil || f.volume != "" {
		t.Fatal("volume or container created before rejection")
	}
	f.imageVolumes = map[string]json.RawMessage{"/data": json.RawMessage(`{}`)}
	h, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestModuleContainerConcurrentStopAndStatusAreSerialized(t *testing.T) {
	c, _, s, root := moduleFixture(t)
	h, err := c.StartModule(context.Background(), s, "demo", root, filepath.Join(root, "journal"), 34100, "token")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var err error
			if i%3 == 0 {
				err = h.Stop(context.Background())
			} else {
				_, err = h.State(context.Background())
			}
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	r, err := readRecord(h.path)
	if err != nil || r.Status != "absent" {
		t.Fatalf("receipt=%+v error=%v", r, err)
	}
}

func TestImageSnapshotCopyHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var dst bytes.Buffer
	n, err := copyImageContext(ctx, &dst, strings.NewReader("image bytes"))
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("copy=%d error=%v", n, err)
	}
}

func TestModuleContainerVolumeIsBoundToProtectedOrigin(t *testing.T) {
	c, f, s, root := moduleFixture(t)
	journal := filepath.Join(root, "journal")
	missing := s
	missing.DataIdentity = ""
	if _, err := c.StartModule(context.Background(), missing, "demo", root, journal, 34100, "token"); err == nil || len(f.calls) != 0 {
		t.Fatal("unbound origin caused daemon effects")
	}
	h, err := c.StartModule(context.Background(), s, "demo", root, journal, 34100, "token")
	if err != nil {
		t.Fatal(err)
	}
	firstVolume := h.record.Volume
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	h, err = c.StartModule(context.Background(), s, "demo", root, journal, 34100, "token")
	if err != nil || h.record.Volume != firstVolume || len(f.volumes) != 1 {
		t.Fatalf("same-origin restart lost volume: %v", err)
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.DataIdentity = strings.Repeat("b", 32)
	h, err = c.StartModule(context.Background(), s, "demo", root, journal, 34100, "token")
	if err != nil {
		t.Fatal(err)
	}
	if h.record.Volume == firstVolume || len(f.volumes) != 2 || f.volumes[firstVolume][dataIdentityLabel] != strings.Repeat("a", 32) {
		t.Fatal("new publisher/install origin reused or removed old data volume")
	}
	if err := h.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func TestDockerEnvironmentRejectsRemoteAndUnavailable(t *testing.T) {
	c, _, _, _ := moduleFixture(t)
	e := c.Environment
	for _, endpoint := range []string{"tcp://localhost:2375", "ssh://host", "npipe://remote/pipe/docker"} {
		e.Endpoint = endpoint
		if _, err := New(e); err == nil {
			t.Fatal("accepted remote/ambiguous endpoint")
		}
	}
	e = c.Environment
	e.Status = "unavailable"
	if _, err := New(e); err == nil {
		t.Fatal("accepted unavailable discovery")
	}
}
