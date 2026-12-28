//go:build windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// setNamedSecurityInfo is replaced by tests.
var setNamedSecurityInfo = windows.SetNamedSecurityInfo

// setAccess also keeps the owner where Windows allows it: what an elevated process
// has created belongs to the administrators, and a normal one cannot name them.
func setAccess(path string, information windows.SECURITY_INFORMATION, owner, group *windows.SID, dacl *windows.ACL) error {
	withOwner := information | windows.OWNER_SECURITY_INFORMATION | windows.GROUP_SECURITY_INFORMATION
	if setNamedSecurityInfo(path, windows.SE_FILE_OBJECT, withOwner, owner, group, dacl, nil) == nil {
		return nil
	}
	return setNamedSecurityInfo(path, windows.SE_FILE_OBJECT, information, nil, nil, dacl, nil)
}

func copyReplacementMetadata(sourcePath string, expected os.FileInfo, target *os.File) error {
	sourceHandle, err := windows.CreateFile(
		windows.StringToUTF16Ptr(sourcePath),
		windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(sourceHandle)
	var handleInfo windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(sourceHandle, &handleInfo); err != nil {
		return err
	}
	if handleInfo.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || handleInfo.NumberOfLinks > 1 {
		return fmt.Errorf("persistence target changed while preparing replacement")
	}
	current, err := os.Stat(sourcePath)
	if err != nil {
		return err
	}
	if !os.SameFile(expected, current) {
		return fmt.Errorf("persistence target changed while preparing replacement")
	}
	descriptor, err := windows.GetSecurityInfo(sourceHandle, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	group, _, err := descriptor.Group()
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	control, _, err := descriptor.Control()
	if err != nil {
		return err
	}
	information := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if control&windows.SE_DACL_PROTECTED != 0 {
		information |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	} else {
		information |= windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	}
	return setAccess(target.Name(), information, owner, group, dacl)
}
