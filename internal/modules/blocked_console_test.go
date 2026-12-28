// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/tests/freeports"
)

const consoleHelperEnv = "GO_WANT_DEXUS_CONSOLE_HELPER"

func TestConsoleHelper(t *testing.T) {
	role := os.Getenv(consoleHelperEnv)
	if role == "" {
		return
	}
	go func() { _ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.NotFoundHandler()) }()
	for i := 0; role == "talks"; i++ {
		fmt.Printf("talks %d %s\n", i, strings.Repeat("x", 80))
		time.Sleep(100 * time.Microsecond)
	}
	if role == "crashes" {
		fmt.Println("the reason of the crash")
		os.Exit(3)
	}
	time.Sleep(2 * startTimeout) // an end even if the test is killed
}

// blockConsole makes the engine's output a full pipe that nobody reads until the test ends.
func blockConsole(t *testing.T) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var filled atomic.Int64
	var stop atomic.Bool
	filling := begin(func() error {
		for !stop.Load() {
			n, err := writer.Write(bytes.Repeat([]byte("."), 1024))
			if err != nil {
				return err
			}
			filled.Add(int64(n))
		}
		return nil
	})
	for before := int64(-1); before != filled.Load() || before == 0; time.Sleep(200 * time.Millisecond) {
		before = filled.Load()
	}
	stdout, logOutput := os.Stdout, log.Writer()
	os.Stdout = writer
	t.Cleanup(func() {
		stop.Store(true)
		go func() { _, _ = io.Copy(io.Discard, reader) }() // left open: closing a pipe in use can hang on Windows
		_ = await(t, "the filler", filling, 10*time.Second)
		os.Stdout = stdout
		log.SetOutput(logOutput)
	})
}

// A user who selects text in the engine's console blocks it for as long as they like.
func TestABlockedConsoleHoldsUpNoModule(t *testing.T) {
	for name, logToConsole := range map[string]bool{"module output": false, "module output and log": true} {
		t.Run(name, func(t *testing.T) {
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			start, end := freeports.Range(t, 11)
			cfg := &config.Config{Server: config.ServerConfig{InternalStart: start, InternalEnd: end}}
			for _, role := range []string{"talks", "quiet", "crashes"} {
				cfg.Modules = append(cfg.Modules, config.Module{Name: role, Command: self, WorkDir: t.TempDir(),
					CommandArgs: []string{self, "-test.run=^TestConsoleHelper$"}})
			}
			m := NewManager(cfg)
			m.SetHostEnv(func(module string, _ uint64) map[string]string { return map[string]string{consoleHelperEnv: module} })
			t.Cleanup(m.Shutdown)
			blockConsole(t)
			if logToConsole {
				log.SetOutput(os.Stdout)
			}

			awaitStatus := func(name string, want ModuleStatus) ModuleSnapshot {
				t.Helper()
				var last ModuleSnapshot
				for deadline := time.Now().Add(startTimeout); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
					found := begin(func() error {
						status, err := m.GetModuleStatus(name)
						if err == nil {
							last = *status
						}
						return err
					})
					if err := await(t, "status of "+name, found, moduleStopTimeout); err == nil && last.Status == want {
						return last
					}
				}
				t.Fatalf("%s is %+v, want %s", name, last, want)
				return last
			}
			for _, module := range []string{"talks", "quiet", "crashes"} {
				if err := await(t, "start of "+module, begin(func() error { return m.StartModule(module) }), moduleStopTimeout); err != nil {
					t.Fatal(err)
				}
			}
			awaitStatus("talks", StatusRunning)
			awaitStatus("quiet", StatusRunning)
			if crashed := awaitStatus("crashes", StatusError); crashed.LastError != "exit status 3" ||
				!strings.Contains(strings.Join(crashed.LogLines, "\n"), "the reason of the crash") {
				t.Fatalf("record of the crash: %+v", crashed)
			}
			before := m.GetLogs("talks")
			for deadline := time.Now().Add(startTimeout); ; time.Sleep(20 * time.Millisecond) {
				if after := m.GetLogs("talks"); len(after) > 0 && len(before) > 0 && after[len(after)-1] != before[len(before)-1] {
					break
				} else if len(before) == 0 {
					before = after
				}
				if time.Now().After(deadline) {
					t.Fatal("the module does not get on with its output")
				}
			}
			for _, module := range []string{"talks", "quiet"} {
				if err := await(t, "stop of "+module, begin(func() error { return m.StopModule(module) }), 2*moduleStopTimeout); err != nil {
					t.Fatal(err)
				}
			}
			if err := await(t, "shutdown", beginShutdown(m), 2*moduleStopTimeout); err != nil {
				t.Fatal(err)
			}
		})
	}
}
