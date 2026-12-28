//go:build windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"encoding/binary"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Junctions exercise the Windows reparse boundary without requiring the
// optional symbolic-link privilege or spawning a command shell in a unit test.
func receiptLinkCases() []string { return []string{"junction_directory"} }
func makeReceiptTestLink(target, link string) error {
	if err := os.Mkdir(link, 0700); err != nil {
		return err
	}
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(link), windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	substitute, err := windows.UTF16FromString(`\??\` + filepath.Clean(target))
	if err != nil {
		return err
	}
	printName, err := windows.UTF16FromString(filepath.Clean(target))
	if err != nil {
		return err
	}
	buffer := make([]byte, 16+2*(len(substitute)+len(printName)))
	binary.LittleEndian.PutUint32(buffer[0:4], windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(buffer[4:6], uint16(len(buffer)-8))
	binary.LittleEndian.PutUint16(buffer[10:12], uint16(2*(len(substitute)-1)))
	binary.LittleEndian.PutUint16(buffer[12:14], uint16(2*len(substitute)))
	binary.LittleEndian.PutUint16(buffer[14:16], uint16(2*(len(printName)-1)))
	for i, unit := range append(substitute, printName...) {
		binary.LittleEndian.PutUint16(buffer[16+2*i:], unit)
	}
	var returned uint32
	return windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT, &buffer[0], uint32(len(buffer)), nil, 0, &returned, nil)
}
