//go:build windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package winjob

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

const helperRole = "GO_WANT_WINJOB_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helperRole) {
	case "wait":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "exit":
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func startSuspended(t *testing.T, role string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperRole+"="+role)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED}
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func TestASuspendedProcessRunsOnlyAfterResume(t *testing.T) {
	cmd := startSuspended(t, "exit")
	job, err := Attach(cmd.Process.Pid)
	require.NoError(t, err)
	t.Cleanup(func() { _ = job.Close() })
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case <-exited:
		t.Fatal("the process ran before it was resumed")
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, Resume(cmd.Process.Pid))
	select {
	case err := <-exited:
		require.NoError(t, err)
	case <-time.After(time.Minute):
		t.Fatal("the resumed process did not run")
	}
}

func TestTerminateEndsEveryProcessAndMayBeRepeated(t *testing.T) {
	first, second := startSuspended(t, "wait"), startSuspended(t, "wait")
	job, err := Attach(first.Process.Pid)
	require.NoError(t, err)
	require.NoError(t, job.assign(uint32(second.Process.Pid)))
	require.NoError(t, Resume(first.Process.Pid)) // the other one stays suspended
	require.NoError(t, job.Terminate(30*time.Second))
	require.NoError(t, job.Terminate(0), "an empty job has nothing to wait for")
	for _, cmd := range []*exec.Cmd{first, second} {
		var exit *exec.ExitError
		require.ErrorAs(t, cmd.Wait(), &exit)
	}
	require.NoError(t, job.Close())
	require.NoError(t, job.Close())
	require.NoError(t, job.Terminate(time.Second), "a closed job has nothing left")
}

func TestCloseAloneEndsTheProcess(t *testing.T) {
	cmd := startSuspended(t, "wait")
	job, err := Attach(cmd.Process.Pid)
	require.NoError(t, err)
	require.NoError(t, Resume(cmd.Process.Pid))
	require.NoError(t, job.Close())
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(30 * time.Second):
		t.Fatal("the process outlived its job")
	}
}

func TestAProcessThatIsGoneIsReported(t *testing.T) {
	cmd := startSuspended(t, "wait")
	// The open handle keeps the PID from going to another process.
	held, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	require.NoError(t, err)
	t.Cleanup(func() { _ = windows.CloseHandle(held) })
	require.NoError(t, cmd.Process.Kill())
	_ = cmd.Wait()
	_, err = Attach(cmd.Process.Pid)
	require.ErrorContains(t, err, "assign process")
	require.ErrorContains(t, Resume(cmd.Process.Pid), "no thread found")
}

// The answer must be right at every stack depth, also where the stack grows during the query.
func TestProcessListSurvivesAGrowingStack(t *testing.T) {
	cmd := startSuspended(t, "wait") // stays suspended, so it stays in the job
	job, err := Attach(cmd.Process.Pid)
	require.NoError(t, err)
	t.Cleanup(func() { _ = job.Close() })
	var missed []int
	for depth := range 700 {
		found := make(chan int)
		go atStackDepth(depth, func() {
			held := map[uint32]windows.Handle{}
			_ = job.hold(held)
			for _, process := range held {
				_ = windows.CloseHandle(process)
			}
			found <- len(held)
		})
		if <-found != 1 {
			missed = append(missed, depth)
		}
	}
	require.Empty(t, missed, "stack depths at which the job looked empty")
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
