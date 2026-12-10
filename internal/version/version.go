// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package version

import (
	"fmt"
	"strconv"
)

// Build-time values, injected via -ldflags during release builds:
//
//	-X github.com/quardexus/dexus/internal/version.buildVersion=<semver>
//	-X github.com/quardexus/dexus/internal/version.buildNumber=<number>
//	-X github.com/quardexus/dexus/internal/version.buildDate=<date>
//	-X github.com/quardexus/dexus/internal/version.GitCommit=<sha>
//
// A plain `go build` without ldflags keeps the -dev defaults below. The
// executable never reads version metadata from files next to it at runtime;
// version.json is release metadata only.
var (
	buildVersion = ""
	buildNumber  = ""
	buildDate    = ""
)

var (
	Version     = "0.3.0-dev"
	BuildNumber = 0
	BuildDate   = "unknown"
	GitCommit   = "unknown"
)

func init() {
	if buildVersion != "" {
		Version = buildVersion
	}
	if num, err := strconv.Atoi(buildNumber); err == nil {
		BuildNumber = num
	}
	if buildDate != "" {
		BuildDate = buildDate
	}
}

func Info() string {
	return fmt.Sprintf("Dexus v%s (build #%d)", Version, BuildNumber)
}

func FullInfo() string {
	return fmt.Sprintf("Dexus v%s (build #%d, built: %s, commit: %s)", Version, BuildNumber, BuildDate, GitCommit)
}

func GetVersion() string {
	return Version
}
