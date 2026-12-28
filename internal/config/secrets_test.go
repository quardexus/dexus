// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// hostSecrets is a store of the host with a variable that it cannot open now.
type hostSecrets struct {
	values map[string]map[string]string
	locked map[string][]string
	fail   error
	calls  []string
}

func (h *hostSecrets) Names(module string) []string {
	return slices.Sorted(slices.Values(append(slices.Collect(maps.Keys(h.values[module])), h.locked[module]...)))
}

func (h *hostSecrets) Values(module string) (map[string]string, error) {
	if len(h.locked[module]) > 0 {
		return h.values[module], errors.New("cannot open " + strings.Join(h.locked[module], ", "))
	}
	return h.values[module], nil
}

func (h *hostSecrets) Change(module string, changes map[string]*string) error {
	h.calls = append(h.calls, "change "+module)
	if h.fail != nil {
		return h.fail
	}
	for name, value := range changes {
		h.locked[module] = slices.DeleteFunc(h.locked[module], func(locked string) bool { return locked == name })
		if value != nil {
			h.values[module] = map[string]string{name: *value}
		}
	}
	return nil
}

func (h *hostSecrets) Forget(module string) error {
	h.calls = append(h.calls, "forget "+module)
	if h.fail == nil {
		delete(h.values, module)
		delete(h.locked, module)
	}
	return h.fail
}

func TestHostKeepsTheSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dexus.yml")
	host := &hostSecrets{values: map[string]map[string]string{"app": {"TOKEN": "open"}}, locked: map[string][]string{"app": {"KEY"}}}
	cfg, err := Load(path, host)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AddModule(Module{Name: "app", Command: "app.exe"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.UpdateModuleRuntime("app", ModuleRuntimeUpdate{Command: "app.exe", Env: map[string]string{"MODE": "local"}, SecretEnv: map[string]*string{}}); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 0 {
		t.Fatalf("nothing of the secrets has changed, yet %v", host.calls)
	}
	settings, _ := cfg.GetModuleSettings("app")
	if !slices.Equal(settings.SecretEnvKeys, []string{"KEY", "TOKEN"}) {
		t.Fatalf("names = %v", settings.SecretEnvKeys)
	}
	resolved, _ := cfg.ResolveModule("app")
	if resolved.Env["TOKEN"] != "open" || resolved.Env["MODE"] != "local" || resolved.MissingSecrets == nil || !strings.Contains(resolved.MissingSecrets.Error(), "KEY") {
		t.Fatalf("resolved = %v, %v", resolved.Env, resolved.MissingSecrets)
	}

	// A name that is locked is still taken.
	if err := cfg.UpdateModuleRuntime("app", ModuleRuntimeUpdate{Command: "app.exe", Env: map[string]string{"KEY": "x"}}); err == nil {
		t.Fatal("a plain variable took the name of a locked secret one")
	}
	fresh := "entered again"
	host.fail = errors.New("the disk is full")
	if err := cfg.UpdateModuleRuntime("app", ModuleRuntimeUpdate{Command: "new.exe", SecretEnv: map[string]*string{"KEY": &fresh}}); err == nil {
		t.Fatal("a failed change was reported as done")
	}
	if err := cfg.RemoveModule("app"); err == nil {
		t.Fatal("a failed removal was reported as done")
	}
	if resolved, ok := cfg.ResolveModule("app"); !ok || resolved.Module.Command != "app.exe" {
		t.Fatalf("a failed change stays in the configuration: %v", resolved.Module)
	}
	host.fail = nil
	if err := cfg.UpdateModuleRuntime("app", ModuleRuntimeUpdate{Command: "app.exe", SecretEnv: map[string]*string{"KEY": &fresh}}); err != nil {
		t.Fatal(err)
	}
	if resolved, _ := cfg.ResolveModule("app"); resolved.Env["KEY"] != fresh || resolved.MissingSecrets != nil {
		t.Fatalf("resolved = %v, %v", resolved.Env, resolved.MissingSecrets)
	}
	if err := cfg.UpdateModuleSecrets("app", map[string]*string{"MODE": &fresh}); err == nil {
		t.Fatal("a secret variable took the name of a visible one")
	}
	if err := cfg.UpdateModuleSecrets("other", map[string]*string{"KEY": &fresh}); err == nil {
		t.Fatal("a module that is not there got a secret")
	}
	if err := cfg.UpdateModuleSecrets("app", map[string]*string{"KEY": nil}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.RemoveModule("app"); err != nil || len(host.Names("app")) != 0 {
		t.Fatalf("a removed module keeps its secrets: %v, %v", host.Names("app"), err)
	}
	if files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.secrets.json")); len(files) != 0 {
		t.Fatalf("the engine wrote secrets by itself: %v", files)
	}
}

func TestSecretsFileOfAnotherVersionIsNotOverwritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dexus.yml")
	for _, content := range []string{`{"version":2,"apps":{}}`, `{"version":1,"apps":{"app":{"BAD NAME":"x"}}}`, `not json`} {
		file := secretsPathForConfig(path)
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadFromFile(path); err == nil {
			t.Fatalf("%s was accepted", content)
		}
		if kept, _ := os.ReadFile(file); string(kept) != content {
			t.Fatalf("%s became %s", content, kept)
		}
	}
}
