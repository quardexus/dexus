// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

// Package authtoken generates the bearer tokens that guard local Dexus control
// endpoints, so no endpoint has to fall back to "no token configured means open".
package authtoken

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// tokenBytes is the raw entropy per token; the stored form is hex.
const tokenBytes = 32

// Generate returns a new random bearer token.
func Generate() (string, error) {
	var buf [tokenBytes]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate admin token: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}
