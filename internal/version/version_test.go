// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package version

import (
	"runtime/debug"
	"testing"
)

func TestModuleVersion(t *testing.T) {
	dexus := func(version string, replace *debug.Module) *debug.Module {
		return &debug.Module{Path: modulePath, Version: version, Replace: replace}
	}
	for _, tc := range []struct {
		name string
		info debug.BuildInfo
		want string
	}{
		{"installed with go install", debug.BuildInfo{Main: *dexus("v0.4.2", nil)}, "0.4.2"},
		{"built in a checkout", debug.BuildInfo{Main: *dexus("(devel)", nil)}, ""},
		{"embedded", debug.BuildInfo{Main: debug.Module{Path: "example.com/app", Version: "v9.9.9"}, Deps: []*debug.Module{{Path: "example.com/x", Version: "v1.0.0"}, dexus("v0.4.1", nil)}}, "0.4.1"},
		{"embedded from a fork", debug.BuildInfo{Deps: []*debug.Module{dexus("v0.4.1", &debug.Module{Path: "example.com/fork", Version: "v0.4.9"})}}, "0.4.9"},
		{"embedded from a folder", debug.BuildInfo{Deps: []*debug.Module{dexus("v0.4.1", &debug.Module{Path: "../dexus"})}}, ""},
	} {
		if got := moduleVersion(&tc.info); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFullInfoNamesTheCommitOfACheckout(t *testing.T) {
	settings := []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: "0123456789abcdef0123"}}
	own := debug.BuildInfo{Main: debug.Module{Path: modulePath}, Settings: settings}
	other := debug.BuildInfo{Main: debug.Module{Path: "example.com/app"}, Settings: settings}
	if got := checkout(&own); got != "0123456789ab" {
		t.Errorf("commit = %q", got)
	}
	if got := checkout(&other); got != "" {
		t.Errorf("the commit of another program is shown as ours: %q", got)
	}
	savedVersion, savedCommit := Version, commit
	defer func() { Version, commit = savedVersion, savedCommit }()
	Version, commit = "1.2.3", ""
	if Info() != "Dexus v1.2.3" || FullInfo() != "Dexus v1.2.3" {
		t.Errorf("%q, %q", Info(), FullInfo())
	}
	if commit = "abc"; FullInfo() != "Dexus v1.2.3 (commit abc)" {
		t.Errorf("%q", FullInfo())
	}
}
