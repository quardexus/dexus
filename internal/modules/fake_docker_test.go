// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package modules

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quardexus/dexus/dockerclient"
)

// fakeDockerEnv names the state folder and turns this test binary into a Docker CLI.
const fakeDockerEnv = "DEXUS_TEST_FAKE_DOCKER"

func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeDockerEnv); dir != "" && len(os.Args) > 4 && os.Args[1] == "--host" {
		if err := fakeDocker(filepath.Join(dir, "container.json"), os.Args[3:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeDocker(state string, args []string) error {
	id := strings.Repeat("a", 64)
	container, err := readFakeContainer(state)
	exists := err == nil
	command := strings.Join(args[:2], " ")
	switch {
	case args[0] == "info":
		fmt.Print(`{"ID":"fake","OSType":"linux","Architecture":"amd64","ServerVersion":"1.0"}`)
	case command == "image inspect":
		fmt.Printf(`[{"Id":%q,"Os":"linux","Architecture":"amd64"}]`, args[2])
	case command == "container create":
		container.ID = id
		container.Config.Labels = map[string]string{}
		for i, arg := range args {
			if name, value, ok := strings.Cut(arg, "="); ok && args[i-1] == "--label" {
				container.Config.Labels[name] = value
			}
			if strings.HasPrefix(arg, "sha256:") {
				container.Image = arg
			}
		}
		return writeFakeContainer(state, container)
	case command == "container ls":
		if exists {
			fmt.Print(id)
		}
	case !exists:
		return fmt.Errorf("no such container for %s", command)
	case command == "container inspect":
		return json.NewEncoder(os.Stdout).Encode([]dockerclient.ContainerState{container})
	case command == "container start", command == "container stop":
		container.State.Running = args[1] == "start"
		return writeFakeContainer(state, container)
	case command == "container logs":
		if !container.State.Running {
			fmt.Print("last words")
		}
	case command == "container rm":
		return os.Remove(state)
	}
	return nil
}

func readFakeContainer(state string) (container dockerclient.ContainerState, err error) {
	raw, err := os.ReadFile(state)
	if err == nil {
		err = json.Unmarshal(raw, &container)
	}
	return container, err
}

func writeFakeContainer(state string, container dockerclient.ContainerState) error {
	raw, err := json.Marshal(container)
	if err != nil {
		return err
	}
	return os.WriteFile(state, raw, 0o600)
}

// fakeDockerManager configures "demo" for the fake CLI and returns its container's state file.
func fakeDockerManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(fakeDockerEnv, dir)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := containerVerifierManager(t)
	m.config.Modules[0].RuntimePolicy.ReadinessTimeoutMS = startTimeout.Milliseconds()
	spec := m.config.Modules[0].RuntimePolicy.Container
	spec.Environment = dockerclient.Environment{Executable: self, SHA256: fileSHA256(t, self), Endpoint: "npipe:////./pipe/fake",
		DaemonID: "fake", Version: "1.0", OS: "linux", Arch: "amd64", Status: "ready"}
	if err := os.WriteFile(spec.ArchivePath, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.ArchiveSHA256 = fileSHA256(t, spec.ArchivePath)
	m.SetContainerArchiveVerifier(func(context.Context, io.Reader, string, string) error { return nil })
	return m, filepath.Join(dir, "container.json")
}

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}
