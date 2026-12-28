// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package ownfile

import (
	"testing"

	"golang.org/x/sys/windows"
)

func requireOwnerOnly(t *testing.T, path string) {
	t.Helper()
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := descriptor.Control()
	if err != nil {
		t.Fatal(err)
	}
	if acl.AceCount != 1 || control&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("%d accounts have access, inherited: %v", acl.AceCount, control&windows.SE_DACL_PROTECTED == 0)
	}
}
