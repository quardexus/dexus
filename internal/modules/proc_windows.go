//go:build windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/quardexus/dexus/internal/winjob"
	"golang.org/x/sys/windows"
)

// sysProcAttr hides the console window of spawned module processes and starts
// them suspended: attachModuleProcess resumes a module only once it is in its
// job, so a child it spawns at once cannot be born outside the job.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED}
}

// testHookBeforeAttach lets a test hold the job assignment, the moment a module
// that already ran could have spawned a child outside its job.
var testHookBeforeAttach func()

// killModuleProcess terminates a module process. An already-exited process is
// not an error — stop routinely races with the module's own shutdown.
func killModuleProcess(p *os.Process) error {
	if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

// endModuleProcess is the only stop Windows has for a program without a window
// or a console: it ends at once.
func endModuleProcess(p *os.Process) error { return p.Kill() }

type windowsProcessGuard struct {
	job *winjob.Job
}

// attachModuleProcess places the module in a kill-on-close job. Windows then
// owns the process-tree boundary: stopping the module or losing Dexus closes the
// job and cannot leave a child process locking the module directory.
func attachModuleProcess(p *os.Process) (moduleProcessGuard, error) {
	if testHookBeforeAttach != nil {
		testHookBeforeAttach()
	}
	job, err := winjob.Attach(p.Pid)
	if err != nil {
		return nil, err
	}
	if err := winjob.Resume(p.Pid); err != nil {
		_ = job.Close()
		return nil, err
	}
	return windowsProcessGuard{job}, nil
}

func (g windowsProcessGuard) terminateAndWait(timeout time.Duration) error {
	return g.job.Terminate(timeout)
}

// close ends what is left of the tree before releasing the job. Kill-on-close
// does not wait, and a stop that finds the job already closed has nothing to
// wait on, so the module directory would stay locked after the stop returned.
func (g windowsProcessGuard) close() error {
	err := g.job.Terminate(moduleStopTimeout)
	if closeErr := g.job.Close(); err == nil {
		err = closeErr
	}
	return err
}
