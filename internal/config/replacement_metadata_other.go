//go:build !windows && !linux && !darwin

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config

import "os"

func copyReplacementMetadata(string, os.FileInfo, *os.File) error { return nil }
func restrictSecretMetadata(string) error                         { return nil }
