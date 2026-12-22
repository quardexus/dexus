// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package modules

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/tests/freeports"
)

const outputHelperEnv = "GO_WANT_DEXUS_OUTPUT_HELPER"

func outputManager(t *testing.T, role string, env map[string]string) *Manager {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start, end := freeports.Range(t, 11)
	m := NewManager(&config.Config{
		Server: config.ServerConfig{InternalStart: start, InternalEnd: end},
		Modules: []config.Module{{Name: "demo", Command: self, WorkDir: t.TempDir(),
			CommandArgs: []string{self, "-test.run=^TestOutputHelper$"}}},
	})
	m.SetHostEnv(func(string, uint64) map[string]string {
		values := map[string]string{outputHelperEnv: role}
		for key, value := range env {
			values[key] = value
		}
		return values
	})
	t.Cleanup(m.Shutdown)
	return m
}

func TestOutputHelper(t *testing.T) {
	addressFile := os.Getenv("DEXUS_CHILD_ADDRESS")
	switch role := os.Getenv(outputHelperEnv); role {
	case "":
		return
	case "exit 0", "exit 3": // leaves a child that keeps the output open
		child := exec.Command(os.Args[0], "-test.run=^TestOutputHelper$")
		child.Env = append(os.Environ(), outputHelperEnv+"=child")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := child.Start(); err != nil {
			fmt.Println(err)
			os.Exit(9)
		}
		for {
			if _, err := os.Stat(addressFile); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		fmt.Println("last words")
		if role == "exit 3" {
			os.Exit(3)
		}
		os.Exit(0)
	case "child":
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			os.Exit(9)
		}
		if os.WriteFile(addressFile+".new", []byte(listener.Addr().String()), 0o600) != nil || os.Rename(addressFile+".new", addressFile) != nil {
			os.Exit(9)
		}
		time.Sleep(2 * time.Minute)
	case "lines": // more than a pipe holds, then the readiness port
		for i := range 5000 {
			if _, err := fmt.Printf("line %d %s\n", i, strings.Repeat("x", 80)); err != nil {
				os.Exit(9)
			}
		}
		_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.NotFoundHandler())
	}
	os.Exit(0)
}

// The child must end as well: nothing could stop it later.
func TestModuleEndsWithItsProcessWhileAChildHoldsTheOutput(t *testing.T) {
	t.Parallel()
	for role, want := range map[string]string{"exit 0": "exited without error", "exit 3": "exit status 3"} {
		t.Run(role, func(t *testing.T) {
			addressFile := filepath.Join(t.TempDir(), "address")
			m := outputManager(t, role, map[string]string{"DEXUS_CHILD_ADDRESS": addressFile})
			instance := startedInstance(t, m, "demo")
			for deadline := time.Now().Add(startTimeout); ; time.Sleep(20 * time.Millisecond) {
				if strings.Contains(strings.Join(m.GetLogs("demo"), "\n"), "last words") {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the module did not get to its end")
				}
			}
			select {
			case <-instance.done:
			case <-time.After(20 * time.Second):
				status, _ := m.GetModuleStatus("demo")
				t.Fatalf("the module process has ended, but the module is still %s", status.Status)
			}
			status, err := m.GetModuleStatus("demo")
			if err != nil || status.Status != StatusError || status.LastError != want {
				t.Fatalf("record of the ended module: %+v, %v; want error %q", status, err, want)
			}

			address, err := os.ReadFile(addressFile)
			if err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				connection, err := net.DialTimeout("tcp", string(address), time.Second)
				if err != nil {
					return
				}
				_ = connection.Close()
				if time.Now().After(deadline) {
					t.Fatal("the child of the ended module is still running")
				}
			}
		})
	}
}

// The engine copies module output to its own output, which may be closed.
func TestBrokenEngineOutputDoesNotReachTheModule(t *testing.T) {
	reader, broken, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	defer broken.Close()
	m := outputManager(t, "lines", nil)
	stdout := os.Stdout
	os.Stdout = broken
	defer func() { os.Stdout = stdout }()
	startedInstance(t, m, "demo")
	for deadline := time.Now().Add(startTimeout); ; time.Sleep(20 * time.Millisecond) {
		status, err := m.GetModuleStatus("demo")
		if err != nil || status.Status == StatusError {
			t.Fatalf("the module failed with the engine's output: %+v, %v", status, err)
		}
		if status.Status == StatusRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the module did not become ready")
		}
	}
	lines := m.GetLogs("demo")
	if len(lines) != maxLogLines || !strings.Contains(lines[len(lines)-1], "line 4999 ") {
		t.Fatalf("the log has %d lines and ends with %q", len(lines), lines[max(0, len(lines)-1):])
	}
}
