// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

//go:build windows

package modules_test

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
	"github.com/quardexus/dexus/internal/modules"
	"github.com/quardexus/dexus/tests/freeports"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

const processTreeHelperRole = "GO_WANT_DEXUS_PROCESS_TREE_HELPER"

func TestManager_StopWaitsForEntireWindowsProcessTree(t *testing.T) {
	moduleDir := filepath.Join(t.TempDir(), "installed", "process-tree")
	require.NoError(t, os.MkdirAll(moduleDir, 0755))

	sourceExecutable, err := os.Executable()
	require.NoError(t, err)
	moduleExecutable := filepath.Join(moduleDir, "process-tree.exe")
	require.NoError(t, copyExecutable(sourceExecutable, moduleExecutable))

	readyFile := filepath.Join(moduleDir, "child.ready")
	start, end := freeports.Range(t, 11)
	cfg := &config.Config{
		Server: config.ServerConfig{
			InternalStart: start,
			InternalEnd:   end,
		},
		Modules: []config.Module{
			{
				Name:        "process-tree",
				Command:     moduleExecutable,
				CommandArgs: []string{moduleExecutable, "-test.run=TestManager_WindowsProcessTreeHelper"},
				WorkDir:     moduleDir,
			},
		},
	}

	manager := modules.NewManager(cfg)
	manager.SetHostEnv(func(string, uint64) map[string]string {
		return map[string]string{
			processTreeHelperRole: "parent",
			"DEXUS_CHILD_READY":   readyFile,
		}
	})
	require.NoError(t, manager.StartModule("process-tree"))
	t.Cleanup(manager.Shutdown)

	var childPID int
	require.Eventually(t, func() bool {
		raw, readErr := os.ReadFile(readyFile)
		if readErr != nil {
			return false
		}
		childPID, readErr = strconv.Atoi(strings.TrimSpace(string(raw)))
		return readErr == nil && childPID > 0
	}, startTimeout, 25*time.Millisecond, "child process did not start")
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(childPID))
	require.NoError(t, err)
	defer windows.CloseHandle(child)

	started := time.Now()
	require.NoError(t, manager.StopModule("process-tree"))
	require.Less(t, time.Since(started), 15*time.Second, "the stop waited for the child, which sleeps 30 s")

	event, err := windows.WaitForSingleObject(child, 0)
	require.NoError(t, err)
	require.Equal(t, uint32(windows.WAIT_OBJECT_0), event, "StopModule returned while the child still ran")
	// Telemetry and antivirus services briefly open an executable that has just
	// run; a child left running would hold the directory for 30 s.
	require.Eventually(t, func() bool {
		return os.Rename(moduleDir, moduleDir+"-stopped") == nil
	}, 5*time.Second, 50*time.Millisecond, "module directory stayed locked")
}

func TestManager_WindowsProcessTreeHelper(t *testing.T) {
	switch os.Getenv(processTreeHelperRole) {
	case "":
		return
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=TestManager_WindowsProcessTreeHelper")
		child.Dir = filepath.Dir(os.Args[0])
		child.Env = append(os.Environ(), processTreeHelperRole+"=child")
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		_ = child.Wait()
		os.Exit(0)
	case "child":
		if err := os.WriteFile(os.Getenv("DEXUS_CHILD_READY"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			os.Exit(3)
		}
		time.Sleep(30 * time.Second)
		os.Exit(0)
	default:
		os.Exit(4)
	}
}

func copyExecutable(source, destination string) error {
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	if _, err = io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err
	}
	return dst.Close()
}
