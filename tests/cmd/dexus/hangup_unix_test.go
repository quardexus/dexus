//go:build !windows

// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The terminal is closed: the modules, which have process groups of their own,
// end with Dexus. Under nohup both go on.
func TestClosedTerminalEndsTheModules(t *testing.T) {
	dir := t.TempDir()
	exe := build(t, dir, "dexus", "../../../cmd/dexus")
	for _, nohup := range []bool{false, true} {
		box := t.TempDir()
		pidFile := filepath.Join(box, "module.pid")
		config := filepath.Join(box, "dexus.yml")
		require.NoError(t, os.WriteFile(config, []byte("server:\n  port: "+strconv.Itoa(freePort(t))+"\nmodules:\n  - name: sleeper\n    command: [/bin/sh, -c, 'echo $$ > "+pidFile+"; exec sleep 300']\n    workdir: "+box+"\n    autostart: true\n"), 0o600))
		cmd := exec.Command(exe, "-config", config, "-no-tui")
		if nohup {
			cmd = exec.Command("nohup", exe, "-config", config, "-no-tui")
		}
		cmd.Dir = box
		require.NoError(t, cmd.Start())
		ended := make(chan struct{})
		go func() { _ = cmd.Wait(); close(ended) }()
		var module int
		require.Eventually(t, func() bool {
			raw, err := os.ReadFile(pidFile)
			if err == nil {
				module, err = strconv.Atoi(strings.TrimSpace(string(raw)))
			}
			return err == nil && module > 0
		}, time.Minute, 50*time.Millisecond, "the module did not start")
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = syscall.Kill(module, syscall.SIGKILL) })

		require.NoError(t, cmd.Process.Signal(syscall.SIGHUP))
		if nohup {
			select {
			case <-ended:
				t.Fatal("Dexus under nohup ended with its terminal")
			case <-time.After(time.Second):
			}
			require.NoError(t, syscall.Kill(module, 0))
			require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
		}
		select {
		case <-ended:
		case <-time.After(time.Minute):
			t.Fatal("Dexus goes on without its terminal")
		}
		require.Eventually(t, func() bool { return syscall.Kill(module, 0) == syscall.ESRCH }, 10*time.Second, 50*time.Millisecond, "the module outlived Dexus")
	}
}
