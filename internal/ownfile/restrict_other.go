//go:build !windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package ownfile

// Restrict does nothing here: the mode of a file is enough.
func Restrict(string) error { return nil }
