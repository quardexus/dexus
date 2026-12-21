// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package modules

import (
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
			for _, entry := range moduleEnvironment(&ModuleInstance{Name: "demo", Environment: tc.module, HostEnvironment: tc.host}) {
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
			if hint != "kept" {
				t.Fatal("a variable that only resembles the token was dropped")
			}
		})
	}
}
