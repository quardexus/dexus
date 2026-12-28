// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package authtoken generates and checks the bearer tokens that guard local
// Dexus control endpoints, so no endpoint has to fall back to "no token
// configured means open".
package authtoken

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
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

// InHeader reports whether an Authorization header carries this token. An
// empty token is in no header.
func InHeader(header, token string) bool {
	supplied, bearer := strings.CutPrefix(header, "Bearer ")
	return bearer && token != "" && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(supplied)), []byte(token)) == 1
}
