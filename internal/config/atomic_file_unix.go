//go:build !windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config

import "os"

func replaceFileDurable(source, target string, targetExists bool) error {
	return os.Rename(source, target)
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
