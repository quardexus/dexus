// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

// Package authtoken generates and persists the bearer tokens that guard local
// Dexus control endpoints, so no endpoint has to fall back to "no token
// configured means open".
package authtoken

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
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

// MustGenerate returns a new random bearer token and panics if the system CSPRNG
// fails, matching how the rest of the engine treats an unusable crypto/rand.
func MustGenerate() string {
	token, err := Generate()
	if err != nil {
		panic(err.Error())
	}
	return token
}

// LoadOrCreate returns the token stored at path, creating it on first use. The
// file is written with O_EXCL so two processes racing to start cannot each end
// up trusting a different token: the loser re-reads the winner's file.
func LoadOrCreate(path string) (string, error) {
	token, err := read(path)
	if err != nil || token != "" {
		return token, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return "", fmt.Errorf("create admin token directory: %w", err)
	}
	token, err = Generate()
	if err != nil {
		return "", err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if os.IsExist(err) {
			return read(path)
		}
		return "", fmt.Errorf("create admin token file: %w", err)
	}
	if _, err := file.WriteString(token + "\n"); err != nil {
		_ = file.Close()
		return "", fmt.Errorf("write admin token file: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("write admin token file: %w", err)
	}
	return token, nil
}

// read returns the token stored at path, or an empty string when the file is
// absent or blank.
func read(path string) (string, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read admin token file: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}
