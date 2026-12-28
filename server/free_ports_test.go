// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package server_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/quardexus/dexus/tests/freeports"
	"github.com/stretchr/testify/require"
)

// freePortsConfig writes a dexus.yml with ports that no other test package uses at that moment.
func freePortsConfig(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "dexus.yml")
	start, end := freeports.Range(t, 11)
	text := fmt.Sprintf("server:\n  internal_port_range:\n    start: %d\n    end: %d\n", start, end)
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}
