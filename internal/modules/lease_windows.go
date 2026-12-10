// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

//go:build windows

package modules

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/sys/windows"
)

type fileModuleLease struct {
	file       *os.File
	overlapped windows.Overlapped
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

	if !spec.configured {
		return lease, nil
	}

	// The configured file keeps every new on-disk artifact in the embedding
	// host's portable tree. The named mutex supplies machine-wide coordination
	// when another installation uses a different portable lease root.
	named, err := acquireNamedModuleLease(spec.digest)
	if err != nil {
		return rollbackModuleLease(lease, err)
	}
	lease.add(named)

	// Older Dexus installations only know the adjacent .dexus-locks location. Probe
	// its exact file without creating the directory or file, and hold it when
	// present so a running legacy process remains mutually exclusive.
	if !strings.EqualFold(filepath.Clean(spec.primaryPath), filepath.Clean(spec.legacyPath)) {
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
	lease := &fileModuleLease{file: f}
	err = windows.LockFileEx(
		windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &lease.overlapped,
	)
	if err != nil {
		_ = f.Close()
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return nil, ErrModuleLeaseHeld
		}
		return nil, fmt.Errorf("lock module lease: %w", err)
	}
	return lease, nil
}

func (l *fileModuleLease) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	err := windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &l.overlapped)
	closeErr := l.file.Close()
	l.file = nil
	if err != nil {
		return errors.Join(fmt.Errorf("unlock module lease: %w", err), closeErr)
	}
	return closeErr
}

type namedModuleLease struct {
	release  chan struct{}
	done     chan struct{}
	once     sync.Once
	resultMu sync.Mutex
	result   error
}

// acquireNamedModuleLease keeps mutex acquisition and release on one locked OS
// thread. Windows mutex ownership is thread-affine even though Go goroutines
// normally migrate between scheduler threads.
func acquireNamedModuleLease(digest string) (io.Closer, error) {
	lease := &namedModuleLease{
		release: make(chan struct{}),
		done:    make(chan struct{}),
	}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(lease.done)

		name, err := windows.UTF16PtrFromString("Global\\Quardexus.Dexus.ModuleLease.v1." + digest)
		if err != nil {
			ready <- fmt.Errorf("encode module lease mutex name: %w", err)
			return
		}
		handle, createErr := windows.CreateMutex(nil, false, name)
		if handle == 0 {
			ready <- fmt.Errorf("create module lease mutex: %w", createErr)
			return
		}
		if createErr != nil && !errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
			_ = windows.CloseHandle(handle)
			ready <- fmt.Errorf("create module lease mutex: %w", createErr)
			return
		}

		waitResult, waitErr := windows.WaitForSingleObject(handle, 0)
		if waitErr != nil {
			_ = windows.CloseHandle(handle)
			ready <- fmt.Errorf("wait for module lease mutex: %w", waitErr)
			return
		}
		if waitResult != windows.WAIT_OBJECT_0 && waitResult != windows.WAIT_ABANDONED {
			_ = windows.CloseHandle(handle)
			if waitResult == uint32(windows.WAIT_TIMEOUT) {
				ready <- ErrModuleLeaseHeld
			} else {
				ready <- fmt.Errorf("wait for module lease mutex: unexpected result %#x", waitResult)
			}
			return
		}

		ready <- nil
		<-lease.release
		releaseErr := windows.ReleaseMutex(handle)
		closeErr := windows.CloseHandle(handle)
		lease.resultMu.Lock()
		lease.result = errors.Join(releaseErr, closeErr)
		lease.resultMu.Unlock()
	}()

	if err := <-ready; err != nil {
		<-lease.done
		return nil, err
	}
	return lease, nil
}

func (l *namedModuleLease) Close() error {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		close(l.release)
		<-l.done
	})
	l.resultMu.Lock()
	defer l.resultMu.Unlock()
	if l.result != nil {
		return fmt.Errorf("release module lease mutex: %w", l.result)
	}
	return nil
}

type moduleLeaseDirectoryResolver func(path string, allowMissing bool) (string, error)

func resolveConfiguredModuleLeaseWorkIdentity(workDir, configuredRoot string) (string, error) {
	return resolveConfiguredModuleLeaseWorkIdentityWithResolver(
		workDir,
		configuredRoot,
		canonicalModuleLeaseDirectory,
	)
}

func resolveConfiguredModuleLeaseWorkIdentityWithResolver(
	workDir, configuredRoot string,
	resolve moduleLeaseDirectoryResolver,
) (string, error) {
	canonicalWorkDir, err := resolve(workDir, false)
	if err != nil {
		return "", fmt.Errorf("resolve module work directory storage: %w", err)
	}
	canonicalRoot, err := resolve(configuredRoot, true)
	if err != nil {
		return "", fmt.Errorf("resolve module lease directory storage: %w", err)
	}

	workShare, workRemote, err := moduleLeaseNetworkShare(canonicalWorkDir)
	if err != nil {
		return "", fmt.Errorf("resolve module work directory storage: %w", err)
	}
	rootShare, rootRemote, err := moduleLeaseNetworkShare(canonicalRoot)
	if err != nil {
		return "", fmt.Errorf("resolve module lease directory storage: %w", err)
	}
	if workRemote != rootRemote || (workRemote && !strings.EqualFold(workShare, rootShare)) {
		return "", fmt.Errorf(
			"%w: work directory %q and lease directory %q must use the same SMB share",
			ErrModuleLeaseRootMismatch,
			workDir,
			configuredRoot,
		)
	}
	return canonicalWorkDir, nil
}

// canonicalModuleLeaseDirectory resolves mapped drives, UNC paths, symlinks,
// and junctions to the path Windows reports for the opened directory. The
// configured lock directory is allowed not to exist yet, so its closest
// existing ancestor is resolved and the missing suffix is appended.
func canonicalModuleLeaseDirectory(path string, allowMissing bool) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	candidate := filepath.Clean(absolute)
	missing := make([]string, 0, 4)
	for {
		canonical, err := canonicalExistingModuleLeaseDirectory(candidate)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				canonical = filepath.Join(canonical, missing[i])
			}
			return filepath.Clean(canonical), nil
		}
		if !allowMissing || !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(candidate)
		if parent == candidate {
			return "", err
		}
		missing = append(missing, filepath.Base(candidate))
		candidate = parent
	}
}

func canonicalExistingModuleLeaseDirectory(path string) (string, error) {
	pointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(
		pointer,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle)

	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return "", err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return "", fmt.Errorf("path is not a directory: %q", path)
	}

	size := uint32(512)
	for {
		buffer := make([]uint16, size)
		length, err := windows.GetFinalPathNameByHandle(handle, &buffer[0], size, 0)
		if err != nil {
			return "", err
		}
		if length >= size {
			size = length + 1
			continue
		}
		if length == 0 {
			//lint:ignore ST1005 starts with the proper noun Windows
			return "", fmt.Errorf("Windows returned an empty final path for %q", path)
		}
		return normalizeWindowsModuleLeasePath(windows.UTF16ToString(buffer[:length])), nil
	}
}

func normalizeWindowsModuleLeasePath(path string) string {
	lower := strings.ToLower(path)
	if strings.HasPrefix(lower, `\\?\unc\`) {
		return `\\` + path[len(`\\?\UNC\`):]
	}
	if strings.HasPrefix(lower, `\??\unc\`) {
		return `\\` + path[len(`\??\UNC\`):]
	}
	if strings.HasPrefix(lower, `\\?\`) {
		return path[len(`\\?\`):]
	}
	return path
}

func moduleLeaseNetworkShare(path string) (string, bool, error) {
	normalized := strings.ReplaceAll(normalizeWindowsModuleLeasePath(path), "/", `\`)
	if !strings.HasPrefix(normalized, `\\`) {
		return "", false, nil
	}
	parts := strings.Split(strings.TrimPrefix(normalized, `\\`), `\`)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", false, fmt.Errorf("invalid UNC path %q", path)
	}
	return `\\` + strings.ToLower(parts[0]) + `\` + strings.ToLower(parts[1]), true, nil
}
