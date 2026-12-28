// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package ownfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteReplacesAFileAndLeavesNothingBeside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	for _, text := range []string{"first", "second"} {
		if err := Write(path, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if raw, err := os.ReadFile(path); err != nil || string(raw) != text {
			t.Fatalf("%q, %v", raw, err)
		}
		requireOwnerOnly(t, path)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 {
		t.Fatalf("%v, %v", left, err)
	}
	if err := Write(filepath.Join(dir, "none", "key"), nil); err == nil {
		t.Fatal("a missing folder is not reported")
	}
}
