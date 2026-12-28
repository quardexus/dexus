//go:build linux || darwin

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Some file systems, for example FUSE and SMB mounts, have no extended attributes.
func TestAtomicWriteFileWithoutExtendedAttributes(t *testing.T) {
	original := listExtendedAttributes
	t.Cleanup(func() { listExtendedAttributes = original })
	for _, tc := range []struct {
		err   error
		saved bool
	}{
		{unix.ENOTSUP, true}, {unix.EOPNOTSUPP, true}, {unix.ENOSYS, true},
		{unix.EIO, false}, {unix.EACCES, false},
	} {
		listExtendedAttributes = func(int, []byte) (int, error) { return 0, tc.err }
		path := filepath.Join(t.TempDir(), "dexus.yml")
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o640); err != nil { // whatever the umask is
			t.Fatal(err)
		}
		want := "old"
		err := atomicWriteFile(path, []byte("new"), 0o600)
		if tc.saved {
			want = "new"
		}
		if (err == nil) != tc.saved {
			t.Fatalf("%v: save error = %v, want success = %t", tc.err, err, tc.saved)
		}
		got, readErr := os.ReadFile(path)
		if readErr != nil || string(got) != want {
			t.Fatalf("%v: file = %q, %v; want %q", tc.err, got, readErr, want)
		}
		if info, statErr := os.Stat(path); statErr != nil || info.Mode().Perm() != 0o640 {
			t.Fatalf("%v: file mode changed: %v, %v", tc.err, info, statErr)
		}
	}
}
