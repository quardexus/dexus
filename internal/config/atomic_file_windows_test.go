//go:build windows

// SPDX-License-Identifier: BSD-3-Clause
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

// An elevated start leaves files behind that belong to the administrators. Windows
// does not let a normal process name such an owner, and the save must not need it.
func TestAtomicWriteFileSavesWhereTheOwnerCannotBeNamed(t *testing.T) {
	system := setNamedSecurityInfo
	defer func() { setNamedSecurityInfo = system }()
	refused := 0
	setNamedSecurityInfo = func(path string, kind windows.SE_OBJECT_TYPE, information windows.SECURITY_INFORMATION, owner, group *windows.SID, dacl, sacl *windows.ACL) error {
		if information&windows.OWNER_SECURITY_INFORMATION != 0 {
			refused++
			return windows.ERROR_INVALID_OWNER
		}
		return system(path, kind, information, owner, group, dacl, sacl)
	}
	path := filepath.Join(t.TempDir(), "dexus.yml")
	for _, text := range []string{"first", "second", "third"} {
		if err := atomicWriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if raw, err := os.ReadFile(path); err != nil || string(raw) != text {
			t.Fatalf("read %q %v", raw, err)
		}
	}
	if refused != 2 {
		t.Fatalf("the owner was asked for %d times, not at each of the two replacements", refused)
	}
}

// The secrets stay with the person, not with the owner of the file: after an
// elevated start that would be the administrators.
func TestSecretsAreReadableForThePersonAndNobodyElse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dexus.secrets.json")
	for _, text := range []string{"first", "second"} {
		if err := atomicWriteFileWithOptions(path, []byte(text), 0o600, atomicWriteOptions{AllowCreate: true, Secret: true}); err != nil {
			t.Fatal(err)
		}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := comparableFileSecurityDescriptor(t, sd.String()), comparableFileSecurityDescriptor(t, "D:P(A;;FA;;;"+user.User.Sid.String()+")"); got != want {
		t.Fatalf("access %s, want %s", got, want)
	}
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
