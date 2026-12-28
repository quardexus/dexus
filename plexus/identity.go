// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/quardexus/dexus/internal/ownfile"
)

var b64 = base64.RawURLEncoding

// NodeID is the Ed25519 public key of a node, unpadded URL-safe base64.
type NodeID string

// IDOf names the owner of a public key.
func IDOf(key ed25519.PublicKey) NodeID { return NodeID(b64.EncodeToString(key)) }

// Key decodes the public key.
func (id NodeID) Key() (ed25519.PublicKey, error) {
	raw, err := b64.DecodeString(string(id))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("plexus: not a node id")
	}
	return raw, nil
}

// Short is the fingerprint people compare. It is never used for trust.
func (id NodeID) Short() string {
	raw, err := b64.DecodeString(string(id))
	if err != nil {
		return "?"
	}
	sum := sha256.Sum256(raw)
	h := hex.EncodeToString(sum[:8])
	return h[:8] + "-" + h[8:]
}

// Signer signs with the node key. The key never leaves its holder.
type Signer interface {
	Public() ed25519.PublicKey
	Sign(message []byte) ([]byte, error)
}

type keySigner struct{ key ed25519.PrivateKey }

// NewSigner wraps a private key held in memory.
func NewSigner(key ed25519.PrivateKey) Signer { return keySigner{key} }

func (s keySigner) Public() ed25519.PublicKey { return s.key.Public().(ed25519.PublicKey) }

func (s keySigner) Sign(message []byte) ([]byte, error) { return ed25519.Sign(s.key, message), nil }

// tlsSigner lets crypto/tls and crypto/x509 use a Signer.
type tlsSigner struct{ Signer }

func (s tlsSigner) Public() crypto.PublicKey { return s.Signer.Public() }

func (s tlsSigner) Sign(_ io.Reader, message []byte, _ crypto.SignerOpts) ([]byte, error) {
	return s.Signer.Sign(message)
}

// signed is an immutable signed document. The exact bytes are kept, so a node
// can verify and forward documents with fields it does not know.
type signed struct {
	Raw []byte `json:"raw"`
	Sig []byte `json:"sig"`
}

func signRaw(s Signer, context string, raw []byte) (signed, error) {
	sig, err := s.Sign(append([]byte(context+"\n"), raw...))
	if err != nil {
		return signed{}, fmt.Errorf("plexus: sign: %w", err)
	}
	return signed{Raw: raw, Sig: sig}, nil
}

func (d signed) verify(context string, by NodeID) error {
	key, err := by.Key()
	if err != nil {
		return err
	}
	if !ed25519.Verify(key, append([]byte(context+"\n"), d.Raw...), d.Sig) {
		return errors.New("plexus: bad signature")
	}
	return nil
}

func (d signed) hash() string {
	sum := sha256.Sum256(d.Raw)
	return b64.EncodeToString(sum[:])
}

// PairingCode is the code two people compare while a device joins. binding
// ties it to one TLS connection, so nobody in the middle can show the same one.
func PairingCode(a, b NodeID, binding []byte) string {
	if b < a {
		a, b = b, a
	}
	h := sha256.New()
	fmt.Fprintf(h, "plexus.code.v1\n%s\n%s\n", a, b)
	h.Write(binding)
	n := binary.BigEndian.Uint64(h.Sum(nil)[:8]) % 1_000_000_000_000
	s := fmt.Sprintf("%012d", n)
	return s[:4] + "-" + s[4:8] + "-" + s[8:]
}

func randomID(prefix string) string {
	var raw [10]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic("plexus: no randomness: " + err.Error())
	}
	return prefix + hex.EncodeToString(raw[:])
}

// ownedID makes an id out of its author: nobody else can write a record that
// takes the place of this one.
func ownedID(prefix string, author NodeID, nonce string) string {
	sum := sha256.Sum256([]byte(prefix + "\n" + string(author) + "\n" + nonce))
	return prefix + hex.EncodeToString(sum[:10])
}

// LoadSigner returns the key kept in dir and creates it on the first start.
func LoadSigner(dir string) (Signer, error) {
	path := filepath.Join(dir, "device.key")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		return NewSigner(key), ownfile.Write(path, []byte(b64.EncodeToString(key.Seed())))
	}
	if err != nil {
		return nil, err
	}
	seed, err := b64.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("plexus: %s is not a device key", path)
	}
	return NewSigner(ed25519.NewKeyFromSeed(seed)), nil
}
