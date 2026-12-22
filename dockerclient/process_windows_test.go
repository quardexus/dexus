//go:build windows

// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/windows"
)

// The answer must be right at every stack depth, also where the stack grows during the query.
func TestJobProcessesSurviveAGrowingStack(t *testing.T) {
	process := exec.Command(os.Args[0], "-test.run=^$")
	configureCommand(process) // stays suspended, so it stays in the job
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(job) })
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(process.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if err := windows.AssignProcessToJobObject(job, handle); err != nil {
		t.Fatal(err)
	}

	var missed []int
	for depth := range 700 {
		found := make(chan int)
		go atStackDepth(depth, func() {
			handles, _ := jobProcesses(job)
			for _, handle := range handles {
				_ = windows.CloseHandle(handle)
			}
			found <- len(handles)
		})
		if <-found != 1 {
			missed = append(missed, depth)
		}
	}
	if len(missed) != 0 {
		t.Fatalf("the job looked empty at stack depths %v", missed)
	}
}

//go:noinline
func atStackDepth(depth int, f func()) byte {
	var frame [64]byte
	if depth == 0 {
		f()
		return frame[0]
	}
	frame[depth%64] = byte(depth)
	return atStackDepth(depth-1, f) + frame[(depth+1)%64]
}
