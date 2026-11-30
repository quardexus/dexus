//go:build windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package dockerclient_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quardexus/dexus/dockerclient"
	"golang.org/x/sys/windows"
)

// The owned helper is a CLI executable, not a Docker daemon. It proves native
// process ownership only; daemon-side effects require separate reconciliation.
func TestMain(m *testing.M) {
	role := os.Getenv("MDX_DOCKER_CLI_HELPER")
	if role == "child" {
		if os.WriteFile(os.Getenv("MDX_DOCKER_CHILD_READY"), []byte(strconv.Itoa(os.Getpid())), 0600) != nil {
			os.Exit(3)
		}
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	if role == "parent" {
		args := strings.Join(os.Args[1:], " ")
		if strings.Contains(args, "info --format") {
			fmt.Print(`{"ID":"owned-fixture","OSType":"linux","Architecture":"amd64","ServerVersion":"fixture"}`)
			os.Exit(0)
		}
		if strings.Contains(args, "container ls") {
			child := exec.Command(os.Args[0])
			child.Dir = filepath.Dir(os.Args[0])
			child.Env = append(os.Environ(), "MDX_DOCKER_CLI_HELPER=child")
			if child.Start() != nil {
				os.Exit(4)
			}
			deadline := time.Now().Add(4 * time.Second)
			for {
				if _, err := os.Stat(os.Getenv("MDX_DOCKER_CHILD_READY")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					os.Exit(5)
				}
				time.Sleep(10 * time.Millisecond)
			}
			for {
				if _, err := os.Stat(os.Getenv("MDX_DOCKER_CHILD_RELEASE")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					os.Exit(7)
				}
				time.Sleep(10 * time.Millisecond)
			}
			os.Exit(0)
		}
		os.Exit(6)
	}
	os.Exit(m.Run())
}

// QBX-03/STK-12: a child that outlives the CLI must not retain its executable
// directory after either normal completion or cancellation of the CLI.
func TestDockerCLIJoinsOwnedWindowsProcessTree(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprint("cancel=", cancelled), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "cli")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			src, err := os.Open(exe)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			owned := filepath.Join(root, "docker-fixture.exe")
			dst, err := os.OpenFile(owned, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.New()
			if _, err = io.Copy(io.MultiWriter(dst, hash), src); err != nil {
				t.Fatal(err)
			}
			if err = dst.Close(); err != nil {
				t.Fatal(err)
			}
			ready := filepath.Join(root, "child.ready")
			release := filepath.Join(root, "child.release")
			t.Setenv("MDX_DOCKER_CLI_HELPER", "parent")
			t.Setenv("MDX_DOCKER_CHILD_READY", ready)
			t.Setenv("MDX_DOCKER_CHILD_RELEASE", release)
			client, err := dockerclient.New(dockerclient.Environment{Executable: owned, SHA256: hex.EncodeToString(hash.Sum(nil)), Endpoint: "npipe:////./pipe/owned-fixture", DaemonID: "owned-fixture", OS: "linux", Arch: "amd64", Version: "fixture", Status: "ready"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := client.Run(ctx, "container", "ls"); done <- err }()
			deadline := time.Now().Add(4 * time.Second)
			for {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				if time.Now().After(deadline) {
					cancel()
					<-done
					t.Fatal("child never ready")
				}
				time.Sleep(10 * time.Millisecond)
			}
			pidBytes, err := os.ReadFile(ready)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(pidBytes))
			if err != nil {
				t.Fatal(err)
			}
			childHandle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(childHandle)
			if cancelled {
				cancel()
			} else if err = os.WriteFile(release, []byte("complete"), 0600); err != nil {
				t.Fatal(err)
			}
			err = <-done
			if cancelled && err == nil {
				t.Fatal("cancelled CLI reported success")
			}
			if !cancelled && err != nil {
				t.Fatal(err)
			}
			state, waitErr := windows.WaitForSingleObject(childHandle, 0)
			if waitErr != nil || state != windows.WAIT_OBJECT_0 {
				t.Fatalf("CLI child still active: state=%d err=%v", state, waitErr)
			}
			// The process handle is authoritative. Filesystem/antivirus release
			// can trail process termination briefly, so assess it separately.
			deadline = time.Now().Add(time.Second)
			for {
				err = os.Rename(root, root+"-stopped")
				if err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("terminated CLI directory remained locked", err)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}
