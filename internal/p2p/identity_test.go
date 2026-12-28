// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// An existing identity.json created with the v1 node key format keeps its node ID.
const (
	legacyPublicKey   = "ebVWLo_mVPlAeLES6KmLp5AfhTrmlb7X4OORC60ElmQ"
	legacyFingerprint = "65b60673-d6ed884b"
)

// Recreate the original synthetic fixture at test time. The expected
// public key and node ID above remain independent compatibility checks.
func legacyPrivateKey() string {
	var seed [ed25519.SeedSize]byte
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	return b64.EncodeToString(ed25519.NewKeyFromSeed(seed[:]))
}

func TestExistingIdentityFileKeepsNodeID(t *testing.T) {
	dir := t.TempDir()
	file := `{
  "public_key": "` + legacyPublicKey + `",
  "private_key": "` + legacyPrivateKey() + `",
  "created_at": "2026-01-02T03:04:05Z"
}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "identity.json"), []byte(file), 0600))

	node, err := NewNode(NodeConfig{DataDir: dir})
	require.NoError(t, err)
	require.Equal(t, legacyFingerprint, node.ID())

	env, err := node.HelloEnvelope("")
	require.NoError(t, err)
	require.Equal(t, legacyPublicKey, env.Pubkey)
	require.NoError(t, VerifyEnvelope(*env, time.Now()))
}

func TestNewIdentityFileIsOwnerOnlyAndReloads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "identity.json")
	first, err := loadOrCreateIdentity(path)
	require.NoError(t, err)
	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, os.FileMode(0600), info.Mode().Perm())
	}
	second, err := loadOrCreateIdentity(path)
	require.NoError(t, err)
	require.Equal(t, first.fingerprint(), second.fingerprint())
	require.Equal(t, first.publicString(), second.publicString())
}

func TestCorruptIdentityFileIsRefused(t *testing.T) {
	for name, content := range map[string]string{
		"not json":        "{",
		"short public":    `{"public_key":"AAAA","private_key":"` + legacyPrivateKey() + `"}`,
		"short private":   `{"public_key":"` + legacyPublicKey + `","private_key":"AAAA"}`,
		"invalid base64":  `{"public_key":"!!!","private_key":"` + legacyPrivateKey() + `"}`,
		"missing private": `{"public_key":"` + legacyPublicKey + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "identity.json"), []byte(content), 0600))
			_, err := NewNode(NodeConfig{DataDir: dir})
			require.Error(t, err)
		})
	}
}

func TestEnvelopeReplayWindow(t *testing.T) {
	node, err := NewNode(NodeConfig{DataDir: t.TempDir()})
	require.NoError(t, err)
	env, err := node.HelloEnvelope("")
	require.NoError(t, err)

	require.NoError(t, VerifyEnvelope(*env, env.Timestamp.Add(maxClockSkew)))
	require.NoError(t, VerifyEnvelope(*env, env.Timestamp.Add(-maxClockSkew)))
	require.Error(t, VerifyEnvelope(*env, env.Timestamp.Add(maxClockSkew+time.Second)))
	require.Error(t, VerifyEnvelope(*env, env.Timestamp.Add(-maxClockSkew-time.Second)))

	undated := *env
	undated.Timestamp = time.Time{}
	require.Error(t, VerifyEnvelope(undated, time.Now()))
}

func TestEnvelopeSignedByAnotherNodeIsRefused(t *testing.T) {
	a, err := NewNode(NodeConfig{DataDir: t.TempDir()})
	require.NoError(t, err)
	b, err := NewNode(NodeConfig{DataDir: t.TempDir()})
	require.NoError(t, err)
	env, err := a.HelloEnvelope("")
	require.NoError(t, err)

	// b's key with a's node ID: the fingerprint no longer matches the sender.
	forged := *env
	forged.Pubkey = b.identity.publicString()
	require.Error(t, VerifyEnvelope(forged, time.Now()))

	// a's key and ID with b's signature over the same bytes.
	resigned := *env
	canonical, err := canonicalEnvelope(resigned)
	require.NoError(t, err)
	resigned.Signature = b.identity.sign(canonical)
	require.Error(t, VerifyEnvelope(resigned, time.Now()))

	garbled := *env
	garbled.Signature = "!!!"
	require.Error(t, VerifyEnvelope(garbled, time.Now()))
}
