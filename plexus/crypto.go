// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

const keySize = 32

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// sealWith encrypts under a contour key; aad binds the text to its place.
func sealWith(key, plain, aad []byte) ([]byte, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plain, aad), nil
}

func openWith(key, sealed, aad []byte) ([]byte, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("plexus: sealed text is too short")
	}
	return aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], aad)
}

// sealTo encrypts for the holder of one X25519 key with a one-time sender key.
func sealTo(box, plain []byte, context string) ([]byte, error) {
	to, err := ecdh.X25519().NewPublicKey(box)
	if err != nil {
		return nil, err
	}
	once, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	key, err := boxKey(once, to, once.PublicKey().Bytes(), box, context)
	if err != nil {
		return nil, err
	}
	sealed, err := sealWith(key, plain, []byte(context))
	if err != nil {
		return nil, err
	}
	return append(once.PublicKey().Bytes(), sealed...), nil
}

func openFrom(private *ecdh.PrivateKey, sealed []byte, context string) ([]byte, error) {
	if len(sealed) < 32 {
		return nil, errors.New("plexus: sealed text is too short")
	}
	from, err := ecdh.X25519().NewPublicKey(sealed[:32])
	if err != nil {
		return nil, err
	}
	key, err := boxKey(private, from, sealed[:32], private.PublicKey().Bytes(), context)
	if err != nil {
		return nil, err
	}
	return openWith(key, sealed[32:], []byte(context))
}

func boxKey(private *ecdh.PrivateKey, peer *ecdh.PublicKey, once, box []byte, context string) ([]byte, error) {
	shared, err := private.ECDH(peer)
	if err != nil {
		return nil, err
	}
	salt := append(append([]byte{}, once...), box...)
	return hkdf.Key(sha256.New, shared, salt, "plexus.box.v1\n"+context, keySize)
}
