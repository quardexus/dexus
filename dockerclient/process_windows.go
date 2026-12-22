//go:build windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED}
}

func resumeCommand(process *os.Process) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(snapshot)
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	if err = windows.Thread32First(snapshot, &entry); err != nil {
		return err
	}
	for {
		if entry.OwnerProcessID == uint32(process.Pid) {
			thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if err != nil {
				return err
			}
			defer windows.CloseHandle(thread)
			previous, err := windows.ResumeThread(thread)
			if err != nil {
				return err
			}
			if previous != 1 {
				//lint:ignore ST1005 starts with the proper noun Docker
				return errors.New("Docker CLI primary thread was not suspended once")
			}
			return nil
		}
		if err = windows.Thread32Next(snapshot, &entry); err != nil {
			return err
		}
	}
}

type jobAccounting struct {
	User, Kernel, PeriodUser, PeriodKernel int64
	Faults, Total, Active, Terminated      uint32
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

// Retain synchronization handles before termination. Job accounting reaches
// zero before Windows has necessarily released every child executable mapping.
func jobProcesses(job windows.Handle) ([]windows.Handle, error) {
	var ids struct {
		Assigned, Count uint32
		IDs             [1024]uintptr
	}
	if err := queryJobInformation(job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&ids)), uint32(unsafe.Sizeof(ids))); err != nil {
		return nil, err
	}
	if ids.Count > uint32(len(ids.IDs)) {
		return nil, errors.New("too many Docker CLI descendants")
	}
	var handles []windows.Handle
	for _, pid := range ids.IDs[:ids.Count] {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			continue
		}
		if err != nil {
			for _, handle := range handles {
				_ = windows.CloseHandle(handle)
			}
			return nil, err
		}
		handles = append(handles, h)
	}
	return handles, nil
}

func guardCommand(process *os.Process) (stop func() error, release func(), err error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			_ = windows.CloseHandle(job)
		}
	}()
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if err = setJobInformation(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return nil, nil, err
	}
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(process.Pid))
	if err != nil {
		return nil, nil, err
	}
	defer windows.CloseHandle(handle)
	if err = windows.AssignProcessToJobObject(job, handle); err != nil {
		return nil, nil, err
	}
	stop = func() error {
		handles, listErr := jobProcesses(job)
		defer func() {
			for _, handle := range handles {
				_ = windows.CloseHandle(handle)
			}
		}()
		if err := windows.TerminateJobObject(job, 1); err != nil {
			return err
		}
		if listErr != nil {
			return listErr
		}
		deadline := time.Now().Add(3 * time.Second)
		for _, handle := range handles {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				//lint:ignore ST1005 starts with the proper noun Docker
				return errors.New("Docker CLI descendants did not finish termination")
			}
			result, err := windows.WaitForSingleObject(handle, uint32((remaining+time.Millisecond-1)/time.Millisecond))
			if err != nil {
				return err
			}
			if result != windows.WAIT_OBJECT_0 {
				//lint:ignore ST1005 starts with the proper noun Docker
				return errors.New("Docker CLI descendant exit was not confirmed")
			}
		}
		for {
			var accounting jobAccounting
			if err := queryJobInformation(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting))); err != nil {
				return err
			}
			if accounting.Active == 0 {
				return nil
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%d Docker CLI descendants remain active", accounting.Active)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return stop, func() { _ = windows.CloseHandle(job) }, nil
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
