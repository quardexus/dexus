// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package version

import (
	"runtime/debug"
	"strings"
)

// buildVersion is for packagers, set with the linker flag
//
//	-X github.com/quardexus/dexus/internal/version.buildVersion=<semver>
//
// Without it the version is the one of the Go module, "dev" outside a release.
var buildVersion = ""

// Version is the version of this program, without a leading "v".
var Version = "dev"

// commit is the revision of the checkout the program was built in, if Go
// recorded one.
var commit = ""

const modulePath = "github.com/quardexus/dexus"

// moduleVersion is the version Go knows this module by, built alone or into
// another program.
func moduleVersion(info *debug.BuildInfo) string {
	for _, module := range append([]*debug.Module{&info.Main}, info.Deps...) {
		if module.Path != modulePath {
			continue
		}
		if module.Replace != nil {
			module = module.Replace
		}
		if strings.HasPrefix(module.Version, "v") {
			return module.Version[1:]
		}
	}
	return ""
}

// checkout is the short revision Dexus itself was built from; another program's
// is not ours.
func checkout(info *debug.BuildInfo) string {
	if info.Main.Path != modulePath {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value[:min(12, len(setting.Value))]
		}
	}
	return ""
}

func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := moduleVersion(info); v != "" {
			Version = v
		}
		commit = checkout(info)
	}
	if buildVersion != "" {
		Version = buildVersion
	}
}

func Info() string { return "Dexus v" + Version }

// FullInfo also names the commit of a build in a checkout.
func FullInfo() string {
	if commit == "" {
		return Info()
	}
	return Info() + " (commit " + commit + ")"
}

func GetVersion() string {
	return Version
}
