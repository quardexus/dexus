// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

//go:build windows

package modules

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/tests/freeports"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

const jobTreeHelperRole = "GO_WANT_DEXUS_JOB_TREE_HELPER"

// A module that spawns a child the moment it runs keeps that child in its job
// even when Dexus is slow to assign the job: the module stays suspended until it
// is assigned, so Stop ends the whole tree and frees the module directory.
func TestModuleChildSpawnedAtOnceStaysInItsJob(t *testing.T) {
	manager, moduleDir, childPIDFile := jobTreeModule(t, "job-tree", "parent")
	// The job waits until the child exists, which a module that runs before its job
	// gets to; a suspended module cannot, and the wait ends after 5 s.
	testHookBeforeAttach = func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if _, statErr := os.Stat(childPIDFile); statErr == nil {
				return
			}
		}
	}
	t.Cleanup(func() { testHookBeforeAttach = nil })
	require.NoError(t, manager.StartModule("job-tree"))
	t.Cleanup(manager.Shutdown)

	child := openChild(t, childPIDFile)
	require.NoError(t, manager.StopModule("job-tree"))
	requireExited(t, child)
	requireRenamable(t, moduleDir)
}

// A module that exits while its child still runs leaves nothing behind: by the
// time Dexus records the exit, the child is gone and the directory is free. A
// stop that loses the race to that exit relies on the same guarantee.
func TestModuleExitEndsItsChildBeforeItIsRecorded(t *testing.T) {
	manager, moduleDir, childPIDFile := jobTreeModule(t, "job-exit", "orphaning-parent")
	require.NoError(t, manager.StartModule("job-exit"))
	t.Cleanup(manager.Shutdown)
	manager.mu.RLock()
	instance := manager.modules["job-exit"]
	manager.mu.RUnlock()
	require.NotNil(t, instance)

	child := openChild(t, childPIDFile)
	require.NoError(t, os.WriteFile(filepath.Join(moduleDir, "exit"), nil, 0o600))
	select {
	case <-instance.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the module exit was not recorded")
	}
	requireExited(t, child)
	requireRenamable(t, moduleDir)
}

// The answer must be right at every stack depth, also where the stack grows during the query.
func TestJobProcessListSurvivesAGrowingStack(t *testing.T) {
	process := exec.Command(os.Args[0], "-test.run=^$")
	process.SysProcAttr = sysProcAttr() // stays suspended, so it stays in the job
	require.NoError(t, process.Start())
	t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
	job, err := windows.CreateJobObject(nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = windows.CloseHandle(job) })
	handle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(process.Process.Pid))
	require.NoError(t, err)
	defer windows.CloseHandle(handle)
	require.NoError(t, windows.AssignProcessToJobObject(job, handle))

	var missed []int
	for depth := range 700 {
		found := make(chan int)
		go atStackDepth(depth, func() {
			held := map[uint32]windows.Handle{}
			_ = holdJobProcesses(job, held)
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

// jobTreeModule installs a copy of this test binary as a module that runs the
// given helper role.
func jobTreeModule(t *testing.T, name, role string) (*Manager, string, string) {
	t.Helper()
	moduleDir := filepath.Join(t.TempDir(), "installed", name)
	require.NoError(t, os.MkdirAll(moduleDir, 0o755))
	self, err := os.Executable()
	require.NoError(t, err)
	exe := filepath.Join(moduleDir, name+".exe")
	require.NoError(t, copyTestExecutable(self, exe))
	childPIDFile := filepath.Join(moduleDir, "child.pid")

	start, end := freeports.Range(t, 11)
	manager := NewManager(&config.Config{
		Server:  config.ServerConfig{InternalStart: start, InternalEnd: end},
		Modules: []config.Module{{Name: name, Command: exe, CommandArgs: []string{exe, "-test.run=TestModuleJobTreeHelper"}, WorkDir: moduleDir}},
	})
	manager.SetHostEnv(func(string, uint64) map[string]string {
		return map[string]string{
			jobTreeHelperRole:   role,
			"DEXUS_CHILD_PID":   childPIDFile,
			"DEXUS_PARENT_EXIT": filepath.Join(moduleDir, "exit"),
		}
	})
	return manager, moduleDir, childPIDFile
}

// openChild holds a handle to the module's child, so the later check cannot
// meet another process that reused its PID.
func openChild(t *testing.T, pidFile string) windows.Handle {
	t.Helper()
	var pid int
	require.Eventually(t, func() bool {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && pid > 0
	}, startTimeout, 25*time.Millisecond, "the child did not start")
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	require.NoError(t, err)
	t.Cleanup(func() { _ = windows.CloseHandle(process) })
	return process
}

func requireExited(t *testing.T, process windows.Handle) {
	t.Helper()
	event, err := windows.WaitForSingleObject(process, 0)
	require.NoError(t, err)
	require.Equal(t, uint32(windows.WAIT_OBJECT_0), event, "the child outlived its module")
}

// requireRenamable expects the module directory to be free soon: telemetry and
// antivirus services briefly open an executable that has just run, which is why
// the installer retries its rename too. A leftover child would hold it for 30 s.
func requireRenamable(t *testing.T, dir string) {
	t.Helper()
	require.Eventually(t, func() bool { return os.Rename(dir, dir+"-moved") == nil }, 5*time.Second, 50*time.Millisecond, "the module directory stayed locked")
}

func TestModuleJobTreeHelper(t *testing.T) {
	role := os.Getenv(jobTreeHelperRole)
	switch role {
	case "":
		return
	case "parent", "orphaning-parent":
		child := exec.Command(os.Args[0], "-test.run=TestModuleJobTreeHelper")
		child.Dir = filepath.Dir(os.Args[0])
		child.Env = append(os.Environ(), jobTreeHelperRole+"=child")
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		if role == "parent" {
			_ = child.Wait()
			os.Exit(0)
		}
		// Leaves the child running once the test holds it.
		for {
			if _, err := os.Stat(os.Getenv("DEXUS_PARENT_EXIT")); err == nil {
				os.Exit(0)
			}
			time.Sleep(20 * time.Millisecond)
		}
	case "child":
		if err := os.WriteFile(os.Getenv("DEXUS_CHILD_PID"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			os.Exit(3)
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	default:
		os.Exit(4)
	}
}

func copyTestExecutable(source, destination string) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err = io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}
