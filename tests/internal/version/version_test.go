// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package version_test

import (
	"strings"
	"testing"

	"github.com/quardexus/dexus/internal/version"
)

func TestInfo(t *testing.T) {
	info := version.Info()

	if !strings.HasPrefix(info, "Dexus v") {
		t.Errorf("Expected Info() to start with 'Dexus v', got: %s", info)
	}

	if len(info) < 8 { // "Dexus v" + at least one character for version
		t.Errorf("Expected Info() to contain version information, got: %s", info)
	}
}

func TestGetVersion(t *testing.T) {
	version := version.GetVersion()

	if version == "" {
		t.Error("Expected GetVersion() to return non-empty string")
	}

	if len(version) == 0 {
		t.Error("Expected GetVersion() to return version string")
	}
}

func TestFullInfo(t *testing.T) {
	fullInfo := version.FullInfo()

	if !strings.HasPrefix(fullInfo, "Dexus v") {
		t.Errorf("Expected FullInfo() to start with 'Dexus v', got: %s", fullInfo)
	}

	if !strings.Contains(fullInfo, "built:") {
		t.Errorf("Expected FullInfo() to contain 'built:', got: %s", fullInfo)
	}

	if !strings.Contains(fullInfo, "commit:") {
		t.Errorf("Expected FullInfo() to contain 'commit:', got: %s", fullInfo)
	}
}
