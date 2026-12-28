// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
)

// A module that was refused before its process started has no start time.
func TestModuleListHasAStartTimeOnlyForAStartedModule(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(&config.Config{
		Server: config.ServerConfig{Host: "127.0.0.1", Port: 33787},
		Modules: []config.Module{
			{Name: "refused", Command: self, CommandArgs: []string{self, "-test.run=^$"}, WorkDir: t.TempDir()},
			{Name: "web", WorkDir: t.TempDir()},
		},
	})
	t.Cleanup(server.Shutdown)
	server.moduleManager.SetLaunchValidator(func(name string) error {
		if name == "refused" {
			return errors.New("package check failed")
		}
		return nil
	})
	for _, name := range []string{"refused", "web"} {
		if err := server.moduleManager.StartModule(name); err != nil {
			t.Fatal(err)
		}
	}

	var modules map[string]map[string]any
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/modules", nil))
		if err := json.Unmarshal(response.Body.Bytes(), &modules); err != nil {
			t.Fatal(err)
		}
		if modules["refused"]["status"] == "error" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the start was not refused: %v", modules["refused"])
		}
	}
	if started, ok := modules["refused"]["start_time"]; ok {
		t.Fatalf("a module that never started reports the start time %v", started)
	}
	started, err := time.Parse(time.RFC3339, modules["web"]["start_time"].(string))
	if err != nil || time.Since(started) > time.Minute {
		t.Fatalf("start time of the running module: %v, %v", started, err)
	}
}
