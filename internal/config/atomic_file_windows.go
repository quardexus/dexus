//go:build windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config

import (
	"golang.org/x/sys/windows"
)

func replaceFileDurable(source, target string, targetExists bool) error {
	sourcePtr, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	targetPtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(sourcePtr, targetPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func syncDirectory(path string) error {
	// MoveFileEx with MOVEFILE_WRITE_THROUGH provides the Windows durability
	// boundary. Windows does not expose a portable directory fsync handle.
	return nil
}
