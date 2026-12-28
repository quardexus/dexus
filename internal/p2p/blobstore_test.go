// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBlobStorePutOpenHas(t *testing.T) {
	store, err := NewBlobStore(t.TempDir())
	require.NoError(t, err)

	ref, err := store.Put(bytes.NewBufferString("hello p2p"))
	require.NoError(t, err)
	require.True(t, store.Has(ref.SHA256))
	require.Equal(t, int64(len("hello p2p")), ref.Size)

	sum := sha256.Sum256([]byte("hello p2p"))
	require.Equal(t, hex.EncodeToString(sum[:]), ref.SHA256)

	file, err := store.Open(ref.SHA256)
	require.NoError(t, err)
	defer file.Close()
	data, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, "hello p2p", string(data))
}

// Success means that the blob is there, even if the store cannot tell whether it had it.
func TestBlobStorePutNeverReportsALostBlob(t *testing.T) {
	store, err := NewBlobStore(t.TempDir())
	require.NoError(t, err)
	sum := sha256.Sum256([]byte("hello p2p"))
	path := store.path(hex.EncodeToString(sum[:]))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	if runtime.GOOS == "windows" { // a junction needs no privilege there
		require.NoError(t, exec.Command("cmd", "/c", "mklink", "/J", path, path).Run())
	} else {
		require.NoError(t, os.Symlink(path, path))
	}
	_, err = os.Stat(path)
	require.Error(t, err)
	require.False(t, os.IsNotExist(err), "a link to itself is neither present nor missing: %v", err)

	ref, err := store.Put(bytes.NewBufferString("hello p2p"))
	if err == nil {
		require.True(t, store.Has(ref.SHA256), "the store reported a blob that it does not have")
	}
}
