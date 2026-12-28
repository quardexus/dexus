//go:build !windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package dockerclient

import (
	"os"
	"path/filepath"
	"testing"
)

// The program of snap looks at the name it was started by.
func TestLinkOfSnapIsKept(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"snap", "docker-real"} {
		program, link := filepath.Join(root, target), filepath.Join(root, "docker-"+target+"-link")
		if err := os.WriteFile(program, []byte("x"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(program, link); err != nil {
			t.Fatal(err)
		}
		want := program
		if target == "snap" {
			want = link
		}
		if got, err := canonicalExecutable(link); err != nil || got != want {
			t.Errorf("%s: %s, %v", target, got, err)
		}
	}
}
