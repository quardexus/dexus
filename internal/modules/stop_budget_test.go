// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package modules

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/quardexus/dexus/dockerclient"
	"github.com/quardexus/dexus/internal/config"
)

func TestModuleStopBudgetsPreserveNativeAndCoverContainerGrace(t *testing.T) {
	native := &ModuleInstance{}
	container := &ModuleInstance{RuntimePolicy: &config.RuntimePolicy{Container: &dockerclient.ModuleSpec{GraceMS: 60000}}}
	if got := moduleInstanceStopTimeout(native); got != 5*time.Second {
		t.Fatalf("native budget changed: %v", got)
	}
	if got := moduleInstanceStopTimeout(container); got != dockerclient.ModuleStopTimeout || got <= dockerclient.ModuleCleanupTimeout || dockerclient.ModuleCleanupTimeout < 60*time.Second {
		t.Fatalf("container budget cannot cover cleanup/grace: %v", got)
	}
	m := NewManager(&config.Config{})
	m.modules["native"] = native
	if got := m.ModuleShutdownTimeout(); got != 5*time.Second {
		t.Fatalf("native shutdown budget=%v", got)
	}
	m.modules["one"], m.modules["two"] = container, container
	if got := m.ModuleShutdownTimeout(); got != dockerclient.ModuleStopTimeout {
		t.Fatalf("parallel shutdown used wrong/summed budget: %v", got)
	}
}

func TestModuleStopWaitAcceptsAlreadyCompletedCleanupAfterDeadline(t *testing.T) {
	done := make(chan struct{})
	close(done)
	if !waitModuleStopped(done, time.Now().Add(-time.Second)) {
		t.Fatal("confirmed cleanup was reported as timeout")
	}
	if waitModuleStopped(make(chan struct{}), time.Now().Add(-time.Second)) {
		t.Fatal("unconfirmed cleanup was accepted")
	}
	if !waitModuleStopped(nil, time.Now().Add(-time.Second)) {
		t.Fatal("absent process completion required a wait")
	}
}

func TestModuleShutdownStartsContainerCleanupInParallelAndWaits(t *testing.T) {
	m := NewManager(&config.Config{})
	canceled := make(chan string, 2)
	var closers []func()
	for _, name := range []string{"first", "second"} {
		done := make(chan struct{})
		var once sync.Once
		closeDone := func() { once.Do(func() { close(done) }) }
		closers = append(closers, closeDone)
		defer closeDone()
		m.modules[name] = &ModuleInstance{Name: name, Status: StatusRunning, done: done,
			cancel: func() { canceled <- name }, RuntimePolicy: &config.RuntimePolicy{Container: &dockerclient.ModuleSpec{GraceMS: 60000}}}
	}
	shutdown := make(chan struct{})
	go func() { m.Shutdown(); close(shutdown) }()
	for i := 0; i < 2; i++ {
		select {
		case <-canceled:
		case <-time.After(time.Second):
			t.Fatal("shutdown serialized module cancellation")
		}
	}
	select {
	case <-shutdown:
		t.Fatal("shutdown returned before daemon cleanup")
	default:
	}
	closers[0]()
	select {
	case <-shutdown:
		t.Fatal("shutdown ignored the second module cleanup")
	default:
	}
	closers[1]()
	select {
	case <-shutdown:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not finish after all cleanup receipts")
	}
	if len(m.modules) != 0 {
		t.Fatal("confirmed stopped instances remained registered")
	}
}

func TestInitModuleStopsPromptlyOnCanceledContext(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	_ = ln.Close()

	m := NewManager(&config.Config{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		m.initModule(ctx, &ModuleInstance{Name: "demo", Port: port, Parameters: map[string]any{"k": "v"}})
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("initModule ignored context cancellation and kept retrying")
	}
}
