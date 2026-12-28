// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"slices"
	"strings"
	"testing"

	"github.com/quardexus/dexus/internal/config"
)

// The terminal client of a module looks into the same folder as the module.
func TestConsoleGetsTheReferencesOfThePackage(t *testing.T) {
	m := NewManager(&config.Config{})
	t.Cleanup(m.Shutdown)
	env := m.ConsoleEnvironment(4711, config.ModuleRuntime{Env: map[string]string{"URL": "http://127.0.0.1:${PORT}"}, Module: config.Module{Name: "demo", WorkDir: "work",
		RuntimePolicy: &config.RuntimePolicy{AppDir: "app", EnvRefs: map[string]string{"APP_HOME": "host.app_dir", "APP_PORT": "host.port"}}}})
	for _, want := range []string{"APP_HOME=app", "APP_PORT=4711", "URL=http://127.0.0.1:4711", "PORT=4711"} {
		if !slices.Contains(env, want) {
			t.Errorf("%s is missing", want)
		}
	}
	if slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, initTokenEnv+"=") }) {
		t.Error("the secret of the module is handed out")
	}
}
