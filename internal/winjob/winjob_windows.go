//go:build windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package winjob owns a process together with everything it starts, so that
// the whole tree can be ended and waited for.
package winjob

import (
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Job is a kill-on-close job object: Windows ends its processes also when this
// program crashes.
type Job struct {
	mu     sync.Mutex
	handle windows.Handle
}

// Attach puts a process into a job of its own. The process must have been
// created suspended: a child that it starts at once would be born outside.
func Attach(pid int) (*Job, error) {
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	job := &Job{handle: handle}
	if err := job.assign(uint32(pid)); err != nil {
		_ = job.Close()
		return nil, err
	}
	return job, nil
}

func (j *Job) assign(pid uint32) error {
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if err := setInformation(j.handle, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return fmt.Errorf("set job limits: %w", err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(j.handle, process); err != nil {
		return fmt.Errorf("assign process %d to job: %w", pid, err)
	}
	return nil
}

// Resume starts the threads of a process created suspended.
func Resume(pid int) error {
	if err := resumeThreads(uint32(pid)); err != nil {
		return fmt.Errorf("resume process %d: %w", pid, err)
	}
	return nil
}

func resumeThreads(pid uint32) error {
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
		return errors.New("no thread found")
	}
	return nil
}

// Terminate ends the tree and waits for each of its processes: the job drops a
// process from its count before that process has exited and released its files
// and working directory. After Close it does nothing.
func (j *Job) Terminate(timeout time.Duration) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return nil
	}
	held := map[uint32]windows.Handle{}
	defer func() {
		for _, process := range held {
			_ = windows.CloseHandle(process)
		}
	}()
	if err := j.hold(held); err != nil {
		return err
	}
	if err := windows.TerminateJobObject(j.handle, 1); err != nil {
		return err
	}
	// A process created just before the termination is not in the first list.
	if err := j.hold(held); err != nil {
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
			return fmt.Errorf("processes still running after %s", timeout)
		}
	}
	for {
		var info accounting
		if err := queryInformation(j.handle, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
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

// Close releases the job. Windows ends what is left in it, but nobody waits for
// that: call Terminate first when the files of the tree must be free.
func (j *Job) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return nil
	}
	err := windows.CloseHandle(j.handle)
	j.handle = 0
	return err
}

// accounting is JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
type accounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// processIDList is JOBOBJECT_BASIC_PROCESS_ID_LIST with room for 1024 IDs.
type processIDList struct {
	Assigned uint32
	Listed   uint32
	IDs      [1024]uintptr
}

var isProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// hold opens the job's current processes that are not held yet. A tree larger
// than the list is still bounded by the job's own count.
func (j *Job) hold(held map[uint32]windows.Handle) error {
	list := new(processIDList)
	err := queryInformation(j.handle, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(list)), uint32(unsafe.Sizeof(*list)))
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
		if ok, _, _ := isProcessInJob.Call(uintptr(process), uintptr(j.handle), uintptr(unsafe.Pointer(&inJob))); ok == 0 || inJob == 0 {
			_ = windows.CloseHandle(process)
			continue
		}
		held[pid] = process
	}
	return nil
}

// queryInformation keeps info's target in place when the stack grows during the call.
//
//go:uintptrescapes
func queryInformation(job windows.Handle, class int32, info uintptr, size uint32) error {
	return windows.QueryInformationJobObject(job, class, info, size, nil)
}

// setInformation is the same for passing information to Windows.
//
//go:uintptrescapes
func setInformation(job windows.Handle, class uint32, info uintptr, size uint32) error {
	_, err := windows.SetInformationJobObject(job, class, info, size)
	return err
}
