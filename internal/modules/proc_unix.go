//go:build !windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// sysProcAttr puts each module into its own process group so a stop can
// signal the whole tree, not just the direct child.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killModuleProcess kills the module's process group (children included).
// An already-exited process is not an error — stop routinely races with the
// module's own shutdown.
func killModuleProcess(p *os.Process) error {
	err := syscall.Kill(-p.Pid, syscall.SIGKILL)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	// Fall back to the direct process (e.g. the group is gone but the
	// process handle is still valid).
	if kerr := p.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
		return kerr
	}
	return nil
}

// endModuleProcess asks the whole group to end; os/exec kills the module itself
// after moduleOutputTimeout.
func endModuleProcess(p *os.Process) error {
	if err := syscall.Kill(-p.Pid, syscall.SIGTERM); errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return nil
}

type unixProcessGuard struct {
	process *os.Process
}

func attachModuleProcess(p *os.Process) (moduleProcessGuard, error) {
	return &unixProcessGuard{process: p}, nil
}

// terminateAndWait leaves the group the time to save its work that
// endModuleProcess gave it.
func (g *unixProcessGuard) terminateAndWait(timeout time.Duration) error {
	for end := time.Now().Add(min(timeout, moduleOutputTimeout)); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(-g.process.Pid, 0), syscall.ESRCH) {
			return nil
		}
	}
	return killModuleProcess(g.process)
}

// close ends what the module left in its process group, as closing the job does on Windows.
func (g *unixProcessGuard) close() error {
	return killModuleProcess(g.process)
}
