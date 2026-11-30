//go:build windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestAtomicWriteFilePreservesWindowsDACL(t *testing.T) {
	for _, kind := range []string{"inherited", "protected_explicit", "unprotected_explicit"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dexus.yml")
			if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			read := func() *windows.SECURITY_DESCRIPTOR {
				t.Helper()
				sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
					windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
				if err != nil {
					t.Fatal(err)
				}
				return sd
			}
			if kind != "inherited" {
				owner, _, err := read().Owner()
				if err != nil {
					t.Fatal(err)
				}
				// The anonymous deny exercises an explicit ACE without denying the
				// test process access. Retain owner, SYSTEM and administrator access.
				sd, err := windows.SecurityDescriptorFromString("D:(D;;FR;;;AN)(A;;FA;;;" + owner.String() + ")(A;;FA;;;SY)(A;;FA;;;BA)")
				if err != nil {
					t.Fatal(err)
				}
				dacl, _, err := sd.DACL()
				if err != nil {
					t.Fatal(err)
				}
				information := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
				if kind == "protected_explicit" {
					information = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
				}
				if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, information, nil, nil, dacl, nil); err != nil {
					t.Fatal(err)
				}
			}
			want := read()
			wantSDDL := comparableFileSecurityDescriptor(t, want.String())
			for i := 0; i < 2; i++ {
				if err := atomicWriteFile(path, []byte("new"), 0o600); err != nil {
					t.Fatal(err)
				}
				got := read()
				if gotSDDL := comparableFileSecurityDescriptor(t, got.String()); gotSDDL != wantSDDL {
					t.Fatalf("security descriptor changed across atomic replacement:\n got %q\nwant %q", got.String(), want.String())
				}
			}
		})
	}
}

// SetNamedSecurityInfo may set SE_DACL_AUTO_INHERITED while applying an
// unchanged ACL. This records conversion to Windows' automatic inheritance
// model, not an ACE or the flag that protects a DACL from parent inheritance.
// Compare every other SDDL field, including ACE order and SE_DACL_PROTECTED.
// https://learn.microsoft.com/en-us/windows/win32/secauthz/automatic-propagation-of-inheritable-aces
func comparableFileSecurityDescriptor(t *testing.T, sddl string) string {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	if err := sd.SetControl(windows.SE_DACL_AUTO_INHERITED, 0); err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

func TestAtomicWindowsDACLComparisonRetainsAccessSemantics(t *testing.T) {
	const original = "O:SYG:BAD:(D;;FR;;;AN)(A;;FA;;;SY)(A;;FR;;;BA)"
	want := comparableFileSecurityDescriptor(t, original)
	if got := comparableFileSecurityDescriptor(t, "O:SYG:BAD:AI(D;;FR;;;AN)(A;;FA;;;SY)(A;;FR;;;BA)"); got != want {
		t.Fatalf("automatic-inheritance bookkeeping was not normalized: %q != %q", got, want)
	}
	for name, changed := range map[string]string{
		"protected": "O:SYG:BAD:P(D;;FR;;;AN)(A;;FA;;;SY)(A;;FR;;;BA)",
		"owner":     "O:BAG:BAD:(D;;FR;;;AN)(A;;FA;;;SY)(A;;FR;;;BA)",
		"group":     "O:SYG:SYD:(D;;FR;;;AN)(A;;FA;;;SY)(A;;FR;;;BA)",
		"mask":      "O:SYG:BAD:(D;;FR;;;AN)(A;;FR;;;SY)(A;;FR;;;BA)",
		"trustee":   "O:SYG:BAD:(D;;FR;;;AN)(A;;FA;;;SY)(A;;FR;;;BU)",
		"deny":      "O:SYG:BAD:(A;;FR;;;AN)(A;;FA;;;SY)(A;;FR;;;BA)",
		"order":     "O:SYG:BAD:(A;;FA;;;SY)(D;;FR;;;AN)(A;;FR;;;BA)",
		"ace_flags": "O:SYG:BAD:(D;;FR;;;AN)(A;ID;FA;;;SY)(A;;FR;;;BA)",
		"empty":     "O:SYG:BAD:",
		"null":      "O:SYG:BAD:NO_ACCESS_CONTROL",
	} {
		t.Run(name, func(t *testing.T) {
			if got := comparableFileSecurityDescriptor(t, changed); got == want {
				t.Fatalf("comparison hid changed %s: %s", name, changed)
			}
		})
	}
}
