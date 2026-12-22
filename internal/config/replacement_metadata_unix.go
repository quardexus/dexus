//go:build linux || darwin

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

var listExtendedAttributes = unix.Flistxattr

func copyReplacementMetadata(path string, expected os.FileInfo, target *os.File) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	source := os.NewFile(uintptr(fd), path)
	if source == nil {
		unix.Close(fd)
		return fmt.Errorf("open persistence target metadata")
	}
	defer source.Close()
	current, err := source.Stat()
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() || !os.SameFile(expected, current) {
		return fmt.Errorf("persistence target changed while preparing replacement")
	}
	linked, err := fileHasMultipleLinks(path, current)
	if err != nil {
		return err
	}
	if linked {
		return fmt.Errorf("persistence target has multiple hard links")
	}
	if stat, ok := current.Sys().(*syscall.Stat_t); ok {
		if err := target.Chown(int(stat.Uid), int(stat.Gid)); err != nil {
			return fmt.Errorf("preserve persistence owner/group: %w", err)
		}
	}

	size, err := listExtendedAttributes(fd, nil)
	if errors.Is(err, errors.ErrUnsupported) {
		return nil // the file system has none
	}
	if err != nil {
		return fmt.Errorf("list persistence extended attributes: %w", err)
	}
	if size == 0 {
		return nil
	}
	names := make([]byte, size)
	n, err := listExtendedAttributes(fd, names)
	if err != nil {
		return fmt.Errorf("read persistence extended attribute names: %w", err)
	}
	for _, rawName := range bytes.Split(names[:n], []byte{0}) {
		if len(rawName) == 0 {
			continue
		}
		name := string(rawName)
		valueSize, err := unix.Fgetxattr(fd, name, nil)
		if err != nil {
			return fmt.Errorf("size persistence extended attribute %q: %w", name, err)
		}
		value := make([]byte, valueSize)
		read, err := unix.Fgetxattr(fd, name, value)
		if err != nil {
			return fmt.Errorf("read persistence extended attribute %q: %w", name, err)
		}
		if err := unix.Fsetxattr(int(target.Fd()), name, value[:read], 0); err != nil {
			return fmt.Errorf("preserve persistence extended attribute %q: %w", name, err)
		}
	}
	return nil
}

func restrictSecretMetadata(string) error { return nil }
