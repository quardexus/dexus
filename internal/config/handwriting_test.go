// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const handwrittenConfig = `# The gateway of the shop.
server:
  host: 127.0.0.1 # nginx is in front
  port: 7001
  internal_port_range:
    start: 34000
    end: 34999
modules:
  # Orders come in here.
  - name: orders
    command: ["./orders", "--config", "/etc/shop/orders.json"]
    workdir: /opt/shop/orders
    autostart: true # needed at night
    team: checkout
    parameters:
      limit: 10 # per minute
      mail: shop@example.com
  - name: reports
    command: ./reports
    workdir: /opt/shop/reports
    autostart: false
  # - name: old-reports
  #   command: ./reports-v1
launch_profiles:
  orders:
    env:
      MODE: live # not test
`

func loadText(t *testing.T, text string) (*Config, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dexus.yml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, path
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// changedLines returns the lines that only one of the two texts has.
func changedLines(before, after string) (gone, added []string) {
	lines := func(text string) (all []string) {
		for line := range strings.SplitSeq(text, "\n") {
			all = append(all, strings.TrimSpace(line)) // a comment may move a step
		}
		return all
	}
	left, right := lines(before), lines(after)
	for _, line := range left {
		if !slices.Contains(right, line) {
			gone = append(gone, line)
		}
	}
	for _, line := range right {
		if !slices.Contains(left, line) {
			added = append(added, line)
		}
	}
	return gone, added
}

func TestSavingKeepsWhatAPersonHasWritten(t *testing.T) {
	limit := func(value int) map[string]any { return map[string]any{"limit": value, "mail": "shop@example.com"} }
	for _, tc := range []struct {
		name        string
		change      func(*Config) error
		gone, added []string
	}{
		{"autostart", func(c *Config) error { return c.UpdateModuleAutostart("orders", false) },
			[]string{"autostart: true # needed at night"}, []string{"autostart: false # needed at night"}},
		{"parameters", func(c *Config) error { return c.UpdateModuleParameters("orders", limit(20)) },
			[]string{"limit: 10 # per minute"}, []string{"limit: 20 # per minute"}},
		{"new module", func(c *Config) error {
			return c.AddModule(Module{Name: "mail", Command: "./mail", WorkDir: "/opt/shop/mail"})
		}, nil, []string{"- name: mail", "command: ./mail", "workdir: /opt/shop/mail"}},
		{"removed module", func(c *Config) error { return c.RemoveModule("orders") },
			[]string{"# Orders come in here.", "- name: orders", `command: ["./orders", "--config", "/etc/shop/orders.json"]`, "workdir: /opt/shop/orders",
				"autostart: true # needed at night", "team: checkout", "parameters:", "limit: 10 # per minute", "mail: shop@example.com",
				"launch_profiles:", "orders:", "env:", "MODE: live # not test"}, nil},
	} {
		for _, ends := range []string{"\n", "\r\n"} {
			t.Run(tc.name+strings.ReplaceAll(ends, "\r", " crlf"), func(t *testing.T) {
				cfg, path := loadText(t, strings.ReplaceAll(handwrittenConfig, "\n", ends))
				if err := tc.change(cfg); err != nil {
					t.Fatal(err)
				}
				text := readText(t, path)
				if strings.Count(text, "\n") != strings.Count(text, ends) {
					t.Fatal("the line ends have changed")
				}
				gone, added := changedLines(handwrittenConfig, strings.ReplaceAll(text, "\r\n", "\n"))
				if !slices.Equal(gone, tc.gone) || !slices.Equal(added, tc.added) {
					t.Fatalf("lines gone %q, added %q\n%s", gone, added, text)
				}
				again, err := LoadFromFile(path)
				if err != nil || len(again.Modules) != len(cfg.Modules) {
					t.Fatalf("the saved file: %v", err)
				}
			})
		}
	}
}

// A change that cannot be followed is saved all the same.
func TestSavingAConfigurationWithAnchors(t *testing.T) {
	cfg, path := loadText(t, `server: {port: 7001}
modules:
  - &first
    name: first
    command: ./run
    workdir: /opt/first
    autostart: true
    parameters: &shared {limit: 10}
  - <<: *first
    name: second
    parameters: *shared
`)
	if len(cfg.Modules) != 2 || !cfg.Modules[1].Autostart || cfg.Modules[1].Parameters["limit"] != 10 {
		t.Fatalf("read as %+v", cfg.Modules)
	}
	if err := cfg.UpdateModuleAutostart("second", false); err != nil {
		t.Fatal(err)
	}
	if text := readText(t, path); !strings.Contains(text, "<<: *first") || strings.Count(text, "autostart") != 2 {
		t.Fatalf("the anchor was not kept:\n%s", text)
	}
	if err := cfg.UpdateModuleAutostart("first", false); err != nil {
		t.Fatal(err)
	}
	if err := cfg.UpdateModuleParameters("first", map[string]any{"limit": 20}); err != nil {
		t.Fatal(err)
	}
	again, err := LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []int{20, 10} {
		if module := again.Modules[i]; module.Autostart || module.Parameters["limit"] != want || module.WorkDir != "/opt/first" {
			t.Fatalf("module %d was saved as %+v", i, module)
		}
	}
}

// A file that only programs write keeps its form.
func TestSavingAGeneratedConfigurationWritesItWhole(t *testing.T) {
	cfg, path := loadText(t, "server:\n  port: 7001\nmodules:\n- {name: demo, command: ./demo, autostart: false}\n")
	if err := cfg.UpdateModuleAutostart("demo", true); err != nil {
		t.Fatal(err)
	}
	var written, parsed Config
	text := readText(t, path)
	if err := yaml.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatal(err)
	}
	written.Server, written.Modules = parsed.Server, parsed.Modules
	want, err := yaml.Marshal(&written)
	if err != nil || text != string(want) {
		t.Fatalf("written:\n%s\nwant:\n%s", text, want)
	}
}

func TestMisspelledKeysAreNamed(t *testing.T) {
	text := handwrittenConfig + "module: []\n"
	text = strings.Replace(text, "    workdir: /opt/shop/reports\n", "    work_dir: /opt/shop/reports\n    autostrat: true\n", 1)
	want := []string{`line 14: the key "team"`, `line 20: the key "work_dir"`, `line 21: the key "autostrat"`, `line 29: the key "module"`}
	got := unknownKeys([]byte(text))
	if len(got) != len(want) {
		t.Fatalf("named %q", got)
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]+" is unknown") {
			t.Errorf("%q, want %q", got[i], want[i])
		}
	}
}

func TestConfigurationWithoutAFileStaysInMemory(t *testing.T) {
	t.Chdir(t.TempDir())
	const mine = "server:\n  port: 1\n"
	if err := os.WriteFile(DefaultConfigFile, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Server: ServerConfig{Port: 8080}}
	secret := "s"
	if err := cfg.AddModule(Module{Name: "demo", Command: "./demo"}); err != nil {
		t.Fatal(err)
	}
	if err := cfg.UpdateModuleRuntime("demo", ModuleRuntimeUpdate{Command: "./demo", SecretEnv: map[string]*string{"KEY": &secret}}); err != nil {
		t.Fatal(err)
	}
	if resolved, ok := cfg.ResolveModule("demo"); !ok || resolved.Env["KEY"] != "s" {
		t.Fatalf("the module has the environment %v", resolved.Env)
	}
	files, err := os.ReadDir(".")
	if err != nil || len(files) != 1 || readText(t, DefaultConfigFile) != mine {
		t.Fatalf("files of the folder: %v, %v", files, err)
	}
}

func TestAddressesOfTheServer(t *testing.T) {
	for _, tc := range []struct{ text, listen, local string }{
		{"modules: []\n", "127.0.0.1:33787", "127.0.0.1:33787"},
		{"", "127.0.0.1:33787", "127.0.0.1:33787"},
		{"server: {host: 0.0.0.0, port: 80}\n", "0.0.0.0:80", "127.0.0.1:80"},
		{"server: {host: '::', port: 80}\n", "[::]:80", "[::1]:80"},
		{"server: {host: '[::1]', port: 80}\n", "[::1]:80", "[::1]:80"},
		{"server: {host: 192.168.1.5, port: 80}\n", "192.168.1.5:80", "192.168.1.5:80"},
	} {
		cfg, _ := loadText(t, tc.text)
		if listen, local := cfg.Server.ListenAddress(), cfg.Server.LocalAddress(); listen != tc.listen || local != tc.local {
			t.Errorf("%q listens on %s and is reached at %s", tc.text, listen, local)
		}
	}
}
