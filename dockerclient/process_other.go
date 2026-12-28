//go:build !windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func replaceJournal(source, target string) error {
	if err := os.Rename(source, target); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(target))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
func guardCommand(process *os.Process) (func() error, func(), error) {
	return func() error {
		err := syscall.Kill(-process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}, func() {}, nil
}
func resumeCommand(*os.Process) error { return nil }

// canonicalExecutable follows links, except those of snap: its one program tells
// by the name it is started by what to run.
func canonicalExecutable(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil && filepath.Base(resolved) == "snap" {
		return filepath.Abs(path)
	}
	return resolved, err
}
