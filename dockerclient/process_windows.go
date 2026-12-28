//go:build windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/quardexus/dexus/internal/winjob"
	"golang.org/x/sys/windows"
)

func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED}
}

func resumeCommand(process *os.Process) error { return winjob.Resume(process.Pid) }

func guardCommand(process *os.Process) (stop func() error, release func(), err error) {
	job, err := winjob.Attach(process.Pid)
	if err != nil {
		return nil, nil, err
	}
	return func() error { return job.Terminate(3 * time.Second) }, func() { _ = job.Close() }, nil
}

func replaceJournal(source, target string) error {
	a, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	b, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(a, b, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
func canonicalExecutable(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &b[0], uint32(len(b)), 0)
	if err != nil || n == 0 || n >= uint32(len(b)) {
		return "", fmt.Errorf("cannot resolve Docker executable: %v", err)
	}
	p := windows.UTF16ToString(b[:n])
	if strings.HasPrefix(p, `\\?\UNC\`) {
		p = `\\` + strings.TrimPrefix(p, `\\?\UNC\`)
	} else {
		p = strings.TrimPrefix(p, `\\?\`)
	}
	return filepath.Clean(p), nil
}
