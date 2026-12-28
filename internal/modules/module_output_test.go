// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	case "last words", "nothing after":
		fmt.Println("started")
		if role == "last words" {
			fmt.Fprint(os.Stderr, "fatal: cannot open the database")
		}
		os.Exit(3)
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

// Whoever sees that a module has ended must find its last words in the log.
func TestLastLineWithoutANewlineStaysInTheLog(t *testing.T) {
	for role, want := range map[string][]string{
		"last words":    {"started", "[stderr] fatal: cannot open the database"},
		"nothing after": {"started"},
	} {
		t.Run(role, func(t *testing.T) {
			m := outputManager(t, role, nil)
			if err := m.StartModule("demo"); err != nil {
				t.Fatal(err)
			}
			var ended *ModuleSnapshot
			for deadline := time.Now().Add(startTimeout); ; time.Sleep(time.Millisecond) {
				status, err := m.GetModuleStatus("demo")
				if err != nil {
					t.Fatal(err)
				}
				if status.Status == StatusError {
					ended = status
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the module did not end")
				}
			}
			lines := make([]string, len(ended.LogLines))
			for i, line := range ended.LogLines {
				_, lines[i], _ = strings.Cut(line, " ") // the time
			}
			if !slices.Equal(lines, want) {
				t.Fatalf("log of the ended module: %q, want %q", lines, want)
			}
			if ended.LastError != "exit status 3" {
				t.Fatalf("last error %q", ended.LastError)
			}
		})
	}
}

// Docker was quit while an app ran, so its container could not be removed. Once
// Docker is back, Start does that first.
func TestStartFinishesTheCleanupASilentDockerLeft(t *testing.T) {
	m, state := fakeDockerManager(t)
	startedInstance(t, m, "demo")
	for deadline := time.Now().Add(startTimeout); len(m.GetLogs("demo")) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the container did not start")
		}
	}
	if err := os.WriteFile(state+".silent", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.StopModule("demo"); err == nil {
		t.Fatal("a stop without Docker was reported as done")
	}
	if err := m.StartModule("demo"); err == nil || errors.Is(err, ErrModuleLeaseHeld) || !strings.Contains(err.Error(), "container of the last run") {
		t.Fatalf("start while Docker is away: %v", err)
	}
	if err := os.Remove(state + ".silent"); err != nil {
		t.Fatal(err)
	}
	startedInstance(t, m, "demo")
	if err := m.StopModule("demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("a container is left: %v", err)
	}
}

func TestLastWordsOfAContainerStayInTheLog(t *testing.T) {
	m, state := fakeDockerManager(t)
	instance := startedInstance(t, m, "demo")
	for deadline := time.Now().Add(startTimeout); len(m.GetLogs("demo")) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the running container has no log")
		}
	}
	endFakeContainer(t, m, state)
	awaitEnd(t, instance)
	status, err := m.GetModuleStatus("demo")
	if err != nil || status.Status != StatusError || status.LastError != "module container exited" {
		t.Fatalf("record of the ended container: %+v, %v", status, err)
	}
	if len(status.LogLines) != 2 || !strings.HasSuffix(status.LogLines[0], " first words") || !strings.HasSuffix(status.LogLines[1], " last words") {
		t.Fatalf("log of the ended container: %q", status.LogLines)
	}
}

// A progress bar never ends its line, and a broken module may never end one at
// all. Neither may fill the memory of the host.
func TestOutputWithoutLineEndsStaysBounded(t *testing.T) {
	log := func(parts ...string) (*lineWriter, []string) {
		instance := &ModuleInstance{}
		writer := &lineWriter{instance: instance}
		for _, part := range parts {
			if n, err := writer.Write([]byte(part)); n != len(part) || err != nil {
				t.Fatalf("wrote %d of %d: %v", n, len(part), err)
			}
		}
		pending := *writer
		writer.flush()
		lines := make([]string, len(instance.LogLines))
		for i, line := range instance.LogLines {
			_, lines[i], _ = strings.Cut(line, " ")
		}
		return &pending, lines
	}
	bar := make([]string, 5000)
	for i := range bar {
		bar[i] = fmt.Sprintf("\r%4d of 5000", i+1)
	}
	pending, lines := log(append(bar, "\ndone\n")...)
	if !slices.Equal(lines, []string{"5000 of 5000", "done"}) || cap(pending.buf) > 1024 {
		t.Fatalf("a progress bar was logged as %q with a buffer of %d", lines, cap(pending.buf))
	}
	if _, lines := log("10%\r", "20%\r", "30%"); !slices.Equal(lines, []string{"30%"}) {
		t.Fatalf("a bar cut off by the end was logged as %q", lines)
	}
	endless := strings.Repeat("0123456789", maxLogLine/4) // two and a half pieces
	for _, size := range []int{len(endless), 1000, 1} {
		var parts []string
		for rest := endless; rest != ""; rest = rest[min(size, len(rest)):] {
			parts = append(parts, rest[:min(size, len(rest))])
		}
		pending, lines := log(parts...)
		if len(lines) != 3 || strings.Join(lines, "") != endless || len(pending.buf) >= maxLogLine {
			t.Fatalf("written by %d: %d lines, %d bytes waiting", size, len(lines), len(pending.buf))
		}
	}
	if _, lines := log(endless[:maxLogLine], "\n", "next\n", "\n"); len(lines) != 3 || lines[1] != "next" || lines[2] != "" {
		t.Fatalf("after a full piece: %d lines", len(lines))
	}
}

func TestPartsOfALineAreLoggedAsOne(t *testing.T) {
	instance := &ModuleInstance{}
	writer := &lineWriter{instance: instance}
	for _, part := range []string{"fi", "rst\r\nsec", "ond", ""} {
		if _, err := writer.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	writer.flush()
	writer.flush()
	for _, last := range []string{"third\r", "\r"} { // the second one has no text to log
		if _, err := writer.Write([]byte(last)); err != nil {
			t.Fatal(err)
		}
		writer.flush()
	}
	var lines []string
	for _, line := range instance.LogLines {
		_, text, _ := strings.Cut(line, " ")
		lines = append(lines, text)
	}
	if want := []string{"first", "second", "third"}; !slices.Equal(lines, want) {
		t.Fatalf("log %q, want %q", lines, want)
	}
}
