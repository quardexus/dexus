// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quardexus/dexus/internal/ownfile"
)

// maxClockSkew bounds how far an envelope timestamp may drift from local time,
// blocking replay of old envelopes.
const maxClockSkew = 5 * time.Minute

// b64 is URL-safe base64 without padding, the encoding of keys and signatures
// on the wire and in identity.json.
var b64 = base64.RawURLEncoding

// nodeIdentity is the persistent Ed25519 keypair a node signs its envelopes
// with. Its fingerprint is the node ID, so a peer cannot claim another node's
// ID without that node's private key.
type nodeIdentity struct {
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

// identityFile is the on-disk form of <dataDir>/identity.json. The private key
// never leaves the machine and no API returns it.
type identityFile struct {
	PublicKey  string `json:"public_key"`
	PrivateKey string `json:"private_key"`
	CreatedAt  string `json:"created_at"`
}

// loadOrCreateIdentity reads the identity at path, or generates and stores a
// new one with mode 0600 when the file does not exist.
func loadOrCreateIdentity(path string) (*nodeIdentity, error) {
	if data, err := os.ReadFile(path); err == nil {
		var f identityFile
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, fmt.Errorf("parse identity %s: %w", path, err)
		}
		pub, err := b64.DecodeString(f.PublicKey)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("identity %s: bad public key", path)
		}
		priv, err := b64.DecodeString(f.PrivateKey)
		if err != nil || len(priv) != ed25519.PrivateKeySize {
			return nil, fmt.Errorf("identity %s: bad private key", path)
		}
		return &nodeIdentity{pub: pub, priv: priv}, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(identityFile{
		PublicKey:  b64.EncodeToString(pub),
		PrivateKey: b64.EncodeToString(priv),
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := ownfile.Write(path, data); err != nil {
		return nil, err
	}
	return &nodeIdentity{pub: pub, priv: priv}, nil
}

// publicString returns the base64url public key carried in envelopes.
func (id *nodeIdentity) publicString() string { return b64.EncodeToString(id.pub) }

// fingerprint returns the node ID derived from the public key.
func (id *nodeIdentity) fingerprint() string { return fingerprint(id.pub) }

// sign returns a base64url detached signature over msg.
func (id *nodeIdentity) sign(msg []byte) string {
	return b64.EncodeToString(ed25519.Sign(id.priv, msg))
}

// fingerprint is hex(SHA-256(pub)) truncated to 16 characters and grouped as
// "a1b2c3d4-e5f6a7b8".
func fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	h := hex.EncodeToString(sum[:])[:16]
	return h[:8] + "-" + h[8:16]
}

// parsePublic decodes a base64url Ed25519 public key.
func parsePublic(s string) (ed25519.PublicKey, error) {
	raw, err := b64.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, err
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("invalid public key length")
	}
	return ed25519.PublicKey(raw), nil
}

// verifySignature checks a base64url detached signature made by pubB64 over msg.
func verifySignature(pubB64 string, msg []byte, sigB64 string) bool {
	pub, err := parsePublic(pubB64)
	if err != nil {
		return false
	}
	sig, err := b64.DecodeString(strings.TrimSpace(sigB64))
	if err != nil {
		return false
	}
	return ed25519.Verify(pub, msg, sig)
}
