// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package p2p

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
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
