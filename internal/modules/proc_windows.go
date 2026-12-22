//go:build windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package modules

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"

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

type windowsProcessGuard struct {
	mu  sync.Mutex
	job windows.Handle
}

type jobBasicAccountingInformation struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// attachModuleProcess places the module in a kill-on-close Job Object. Windows
// then owns the process-tree boundary: stopping the module or losing Dexus
// closes the job and cannot leave a child process locking the module directory.
func attachModuleProcess(p *os.Process) (moduleProcessGuard, error) {
	if testHookBeforeAttach != nil {
		testHookBeforeAttach()
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	closeJob := true
	defer func() {
		if closeJob {
			_ = windows.CloseHandle(job)
		}
	}()

	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if err = setJobInformation(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		return nil, fmt.Errorf("set job limits: %w", err)
	}

	process, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION,
		false,
		uint32(p.Pid),
	)
	if err != nil {
		return nil, fmt.Errorf("open process %d: %w", p.Pid, err)
	}
	defer windows.CloseHandle(process)

	if err = windows.AssignProcessToJobObject(job, process); err != nil {
		return nil, fmt.Errorf("assign process %d to job: %w", p.Pid, err)
	}
	if err = resumeProcess(uint32(p.Pid)); err != nil {
		return nil, fmt.Errorf("resume process %d: %w", p.Pid, err)
	}

	closeJob = false
	return &windowsProcessGuard{job: job}, nil
}

// resumeProcess starts the threads of a process created suspended.
func resumeProcess(pid uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := 0
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if openErr != nil {
			return openErr
		}
		_, resumeErr := windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread)
		if resumeErr != nil {
			return resumeErr
		}
		resumed++
	}
	if resumed == 0 {
		return fmt.Errorf("no thread found")
	}
	return nil
}

func (g *windowsProcessGuard) terminateAndWait(timeout time.Duration) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.terminateLocked(timeout)
}

// terminateLocked ends the tree and waits for each of its processes: the job
// drops a process from its count before that process has exited and released
// its files and working directory.
func (g *windowsProcessGuard) terminateLocked(timeout time.Duration) error {
	if g.job == 0 {
		return nil
	}

	held := map[uint32]windows.Handle{}
	defer func() {
		for _, process := range held {
			_ = windows.CloseHandle(process)
		}
	}()
	if err := holdJobProcesses(g.job, held); err != nil {
		return err
	}
	if err := windows.TerminateJobObject(g.job, 1); err != nil {
		return err
	}
	// A process created just before the termination is not in the first list.
	if err := holdJobProcesses(g.job, held); err != nil {
		return err
	}

	deadline := time.Now().Add(timeout)
	for _, process := range held {
		wait := max(time.Until(deadline), 0)
		event, err := windows.WaitForSingleObject(process, uint32(wait/time.Millisecond))
		if err != nil {
			return err
		}
		if event != windows.WAIT_OBJECT_0 {
			return fmt.Errorf("module processes still running after %s", timeout)
		}
	}
	for {
		var info jobBasicAccountingInformation
		if err := queryJobInformation(
			g.job,
			windows.JobObjectBasicAccountingInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
		); err != nil {
			return err
		}
		if info.ActiveProcesses == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d processes still active after %s", info.ActiveProcesses, timeout)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// queryJobInformation keeps info's target in place when the stack grows during the call.
//
//go:uintptrescapes
func queryJobInformation(job windows.Handle, class int32, info uintptr, size uint32) error {
	return windows.QueryInformationJobObject(job, class, info, size, nil)
}

// setJobInformation is the same for passing information to Windows.
//
//go:uintptrescapes
func setJobInformation(job windows.Handle, class uint32, info uintptr, size uint32) error {
	_, err := windows.SetInformationJobObject(job, class, info, size)
	return err
}

// jobProcessIDList is JOBOBJECT_BASIC_PROCESS_ID_LIST with room for 1024 IDs.
type jobProcessIDList struct {
	Assigned uint32
	Listed   uint32
	IDs      [1024]uintptr
}

var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// holdJobProcesses opens the job's current processes that are not held yet. A
// tree larger than the list is still bounded by the job's own count.
func holdJobProcesses(job windows.Handle, held map[uint32]windows.Handle) error {
	list := new(jobProcessIDList)
	err := queryJobInformation(job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(list)), uint32(unsafe.Sizeof(*list)))
	if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
		return fmt.Errorf("list job processes: %w", err)
	}
	for _, id := range list.IDs[:min(int(list.Listed), len(list.IDs))] {
		pid := uint32(id)
		if _, ok := held[pid]; ok {
			continue
		}
		process, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			continue // already gone
		}
		// A PID reused by another process right after it left the job is not ours.
		var inJob int32
		if ok, _, _ := procIsProcessInJob.Call(uintptr(process), uintptr(job), uintptr(unsafe.Pointer(&inJob))); ok == 0 || inJob == 0 {
			_ = windows.CloseHandle(process)
			continue
		}
		held[pid] = process
	}
	return nil
}

// close ends what is left of the tree before releasing the job. Kill-on-close
// does not wait, and a stop that finds the job already closed has nothing to
// wait on, so the module directory would stay locked after the stop returned.
func (g *windowsProcessGuard) close() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job == 0 {
		return nil
	}
	err := g.terminateLocked(moduleStopTimeout)
	if closeErr := windows.CloseHandle(g.job); err == nil {
		err = closeErr
	}
	g.job = 0
	return err
}
