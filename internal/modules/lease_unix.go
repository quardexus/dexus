// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

//go:build linux || darwin

package modules

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

type fileModuleLease struct {
	file *os.File
}

func acquireModuleLease(name, workDir, configuredRoot string) (io.Closer, error) {
	spec, err := resolveModuleLeaseSpec(name, workDir, configuredRoot)
	if err != nil || spec.primaryPath == "" {
		return nil, err
	}
	lease := &compositeModuleLease{}
	primary, err := acquireFileModuleLease(spec.primaryPath, true)
	if err != nil {
		return nil, err
	}
	lease.add(primary)

	// Unix builds retain their filesystem lease. Portable release builds are
	// Windows-only, but probing an existing adjacent lease still keeps mixed
	// old/new local processes safe without creating legacy artifacts.
	if spec.configured && filepath.Clean(spec.primaryPath) != filepath.Clean(spec.legacyPath) {
		legacy, err := acquireFileModuleLease(spec.legacyPath, false)
		if err != nil {
			return rollbackModuleLease(lease, err)
		}
		lease.add(legacy)
	}
	return lease, nil
}

func acquireFileModuleLease(path string, create bool) (io.Closer, error) {
	if create {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("create module lease directory: %w", err)
		}
	}
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if !create && errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open module lease: %w", err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrModuleLeaseHeld
		}
		return nil, fmt.Errorf("lock module lease: %w", err)
	}
	return &fileModuleLease{file: f}, nil
}

func (l *fileModuleLease) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	err := unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if err != nil {
		return errors.Join(fmt.Errorf("unlock module lease: %w", err), closeErr)
	}
	return closeErr
}

func resolveConfiguredModuleLeaseWorkIdentity(workDir, _ string) (string, error) {
	return workDir, nil
}
