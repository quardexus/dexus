//go:build !windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config

import (
	"os"
	"syscall"
)

func fileHasMultipleLinks(_ string, info os.FileInfo) (bool, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false, nil
	}
	return stat.Nlink > 1, nil
}
