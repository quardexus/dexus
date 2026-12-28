// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Arguments survive persistence as exact argv, not shell quoting.
func TestModuleStructuredArgvRoundTrip(t *testing.T) {
	for _, argv := range [][]string{{`C:\Program Files\Node\node.exe`, `C:\My App\server.js`, "Unicode 🌿", "", `$(not-executed)`, "semi;colon"}, {"/opt/runtime with spaces/node", "server.js", "--port", "${PORT}"}} {
		module := Module{Name: "argv-module", Command: argv[0], CommandArgs: argv, WorkDir: "/app"}
		raw, err := yaml.Marshal(module)
		if err != nil {
			t.Fatal(err)
		}
		var decoded Module
		if err := yaml.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decoded.CommandArgs, argv) {
			t.Fatalf("argv changed: %q => %q", argv, decoded.CommandArgs)
		}
		rawAgain, err := yaml.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		var again Module
		if err := yaml.Unmarshal(rawAgain, &again); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(again.CommandArgs, argv) {
			t.Fatal("second persistence loses argv")
		}
	}
	legacy := Module{Name: "legacy", Command: "node server.js"}
	raw, err := yaml.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "command: node server.js") {
		t.Fatalf("legacy scalar changed: %s", raw)
	}
}

func TestModuleRuntimeUpdatePersistsStructuredArgv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dexus.yml")
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.AddModule(Module{Name: "argv-module", Command: "old.exe"}); err != nil {
		t.Fatal(err)
	}
	argv := []string{`C:\Program Files\runtime.exe`, `C:\My App\server.js`, "Unicode 🌿", ""}
	if err := cfg.UpdateModuleRuntime("argv-module", ModuleRuntimeUpdate{Command: argv[0], CommandArgs: argv, Version: "2.0.0"}); err != nil {
		t.Fatal(err)
	}
	argv[1] = "mutated caller"
	loaded, err := LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	resolved, ok := loaded.ResolveModule("argv-module")
	if !ok || len(resolved.Module.CommandArgs) != 4 || resolved.Module.CommandArgs[1] == argv[1] {
		t.Fatal("saved argv lost or aliased caller")
	}
	if err := cfg.UpdateModuleRuntime("argv-module", ModuleRuntimeUpdate{Command: "wrong.exe", CommandArgs: []string{"different.exe"}}); err == nil {
		t.Fatal("conflicting argv and command accepted")
	}
}

// The next save would remove a lost argument from the file as well.
func TestModuleCommandListLosesNoEntry(t *testing.T) {
	load := func(t *testing.T, entries string) (*Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "dexus.yml")
		text := "server:\n  port: 33787\nmodules:\n  - name: demo\n    workdir: &empty \"\"\n    version: &version 1.2.3\n    command:\n" + entries
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadFromFile(path)
		raw, readErr := os.ReadFile(path)
		if readErr != nil || string(raw) != text {
			t.Fatalf("loading changed the file: %v\n%s", readErr, raw)
		}
		return cfg, err
	}

	for name, entry := range map[string]string{
		"mapping": "      - --config: app.json\n",
		"list":    "      - [--config, app.json]\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := load(t, "      - node\n      - server.js\n"+entry)
			if err == nil {
				t.Fatalf("loaded without the entry: %q", cfg.Modules[0].CommandArgs)
			}
			if !strings.Contains(err.Error(), `"demo"`) || !strings.Contains(err.Error(), "entry 3") || !strings.Contains(err.Error(), "line 10") {
				t.Fatalf("the error does not point to the entry: %v", err)
			}
		})
	}
	t.Run("alias", func(t *testing.T) {
		cfg, err := load(t, "      - node\n      - *version\n      - *empty\n      - last\n")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := cfg.Modules[0].CommandArgs, []string{"node", "1.2.3", "", "last"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("command entries = %q, want %q", got, want)
		}
	})
}
