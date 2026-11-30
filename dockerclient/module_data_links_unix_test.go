//go:build !windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package dockerclient

import "os"

func receiptLinkCases() []string                    { return []string{"symlink_file", "symlink_directory"} }
func makeReceiptTestLink(target, link string) error { return os.Symlink(target, link) }
