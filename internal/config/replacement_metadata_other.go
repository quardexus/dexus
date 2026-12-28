//go:build !windows && !linux && !darwin

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config

import "os"

func copyReplacementMetadata(string, os.FileInfo, *os.File) error { return nil }
