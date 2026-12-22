// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package modules

import (
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
)

const endingHelperEnv = "GO_WANT_DEXUS_ENDING_HELPER"

func TestEndingHelper(t *testing.T) {
	if os.Getenv(endingHelperEnv) == "1" {
		os.Exit(3)
	}
}

var onlyPorts atomic.Int32

// onlyPort leaves the manager a single port, so each module gets the port of the last one.
func onlyPort(t *testing.T, m *Manager) int {
	t.Helper()
	for range 100 {
		port := 35500 + int(onlyPorts.Add(1))
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			_ = listener.Close()
			m.portRange.start, m.portRange.end = port, port
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

func startedInstance(t *testing.T, m *Manager, name string) *ModuleInstance {
	t.Helper()
	if err := m.StartModule(name); err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.modules[name]
}

func awaitEnd(t *testing.T, instance *ModuleInstance) {
	t.Helper()
	select {
	case <-instance.done:
	case <-time.After(startTimeout):
		t.Fatal("the module did not end")
	}
}

// requireNoRequests listens as the next module on port for longer than a retry takes.
func requireNoRequests(t *testing.T, port int) {
	t.Helper()
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 100)
	next := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received <- r.Method + " " + r.URL.Path + " " + string(body)
	})}
	go func() { _ = next.Serve(listener) }()
	defer next.Close()
	select {
	case request := <-received:
		t.Fatalf("the next module on the port received %q", request)
	case <-time.After(3 * time.Second):
	}
}

// The next module may get the port, and with it whatever is still being sent there.
func TestEndedModuleGetsNoMoreRequests(t *testing.T) {
	t.Run("native", func(t *testing.T) {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		m := NewManager(&config.Config{Modules: []config.Module{{Name: "demo", Command: self, WorkDir: t.TempDir(),
			CommandArgs: []string{self, "-test.run=^TestEndingHelper$"}, Parameters: map[string]any{"password": "secret"}}}})
		m.SetHostEnv(func(string, uint64) map[string]string { return map[string]string{endingHelperEnv: "1"} })
		port := onlyPort(t, m)
		awaitEnd(t, startedInstance(t, m, "demo"))
		requireNoRequests(t, port)
	})
	t.Run("container", func(t *testing.T) {
		m, state := fakeDockerManager(t)
		m.config.Modules[0].Parameters = map[string]any{"password": "secret"}
		m.config.Modules[0].RuntimePolicy.ReadinessTimeoutMS = 60000
		port := onlyPort(t, m)
		instance := startedInstance(t, m, "demo")
		endFakeContainer(t, m, state)
		awaitEnd(t, instance)
		requireNoRequests(t, port)
	})
}

// endFakeContainer waits until the module's container has started and lets it exit.
func endFakeContainer(t *testing.T, m *Manager, state string) {
	t.Helper()
	for deadline := time.Now().Add(startTimeout); ; time.Sleep(20 * time.Millisecond) {
		status, err := m.GetModuleStatus("demo")
		if err != nil || status.Status == StatusError || time.Now().After(deadline) {
			t.Fatalf("the container did not start: %+v, %v", status, err)
		}
		if !status.StartTime.IsZero() {
			break
		}
	}
	container, err := readFakeContainer(state)
	if err != nil {
		t.Fatal(err)
	}
	container.State.Running = false
	if err := writeFakeContainer(state, container); err != nil {
		t.Fatal(err)
	}
}
