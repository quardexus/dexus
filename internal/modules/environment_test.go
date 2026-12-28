// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"maps"
	"runtime"
	"strings"
	"testing"

	"github.com/quardexus/dexus/internal/config"
)

func TestModuleEnvironmentOmitsTheEngineAdminToken(t *testing.T) {
	inherited := config.AdminTokenEnv
	if runtime.GOOS == "windows" {
		inherited = "Dexus_Admin_Token" // names ignore case there
	}
	t.Setenv(inherited, "engine-secret")
	t.Setenv("DEXUS_ADMIN_TOKEN_HINT", "kept")

	for name, tc := range map[string]struct {
		module, host map[string]string
		want         string
	}{
		"inherited":      {},
		"module setting": {module: map[string]string{config.AdminTokenEnv: "own"}, want: "own"},
		"host setting":   {host: map[string]string{config.AdminTokenEnv: "host"}, want: "host"},
	} {
		t.Run(name, func(t *testing.T) {
			var tokens []string
			hint := ""
			for _, entry := range new(Manager).moduleEnvironment(&ModuleInstance{Name: "demo", Environment: tc.module, HostEnvironment: tc.host}) {
				key, value, _ := strings.Cut(entry, "=")
				if strings.EqualFold(key, config.AdminTokenEnv) {
					tokens = append(tokens, value)
				}
				if key == "DEXUS_ADMIN_TOKEN_HINT" {
					hint = value
				}
			}
			if got := strings.Join(tokens, ","); got != tc.want {
				t.Fatalf("admin token values in the module environment = %q, want %q", got, tc.want)
			}
			if hint != "" {
				t.Fatal("an undeclared host variable reached a module")
			}
		})
	}
}

func TestModuleEnvironmentOmitsWhatTheHostHides(t *testing.T) {
	for _, name := range []string{"HOST_TOKEN", "HOST_SECRET", "HOST_TOKEN_HINT", config.AdminTokenEnv} {
		t.Setenv(name, "of the host")
	}
	m := new(Manager)
	token := "HOST_TOKEN"
	if runtime.GOOS == "windows" {
		token = "Host_Token" // names ignore case there
	}
	m.HideEnvironment(token, "HOST_UNSET")
	m.HideEnvironment("HOST_SECRET")
	got := map[string]string{}
	for _, entry := range m.moduleEnvironment(&ModuleInstance{Name: "demo", Environment: map[string]string{"HOST_SECRET": "of the module"}}) {
		if name, value, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "HOST_") || name == config.AdminTokenEnv {
			got[name] = value
		}
	}
	if want := map[string]string{"HOST_SECRET": "of the module"}; !maps.Equal(got, want) {
		t.Fatalf("environment of the module: %v, want %v", got, want)
	}
}

func TestModuleEnvironmentAllowsPlatformAndExplicitGrantsOnly(t *testing.T) {
	t.Setenv("HOST_UNDECLARED", "private")
	t.Setenv("LANG", "C")
	t.Setenv("TZ", "UTC")
	m := new(Manager)
	m.HideEnvironment("TZ")
	got := map[string]string{}
	for _, entry := range m.moduleEnvironment(&ModuleInstance{HostEnvironment: map[string]string{"HOST_EXPLICIT": "ok"}}) {
		name, v, _ := strings.Cut(entry, "=")
		got[name] = v
	}
	if got["HOST_UNDECLARED"] != "" || got["LANG"] != "C" || got["TZ"] != "" || got["HOST_EXPLICIT"] != "ok" {
		t.Fatal("incorrect module environment")
	}
}
