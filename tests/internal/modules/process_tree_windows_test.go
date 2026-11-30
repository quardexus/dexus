//go:build windows

package modules_test

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/modules"
	"github.com/stretchr/testify/require"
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
	cfg := &config.Config{
		Server: config.ServerConfig{
			InternalStart: 35200,
			InternalEnd:   35210,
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

	require.Eventually(t, func() bool {
		_, statErr := os.Stat(readyFile)
		return statErr == nil
	}, 5*time.Second, 25*time.Millisecond, "child process did not start")

	started := time.Now()
	require.NoError(t, manager.StopModule("process-tree"))
	require.Less(t, time.Since(started), 2*time.Second)

	// Running Windows executables lock their directory. A successful immediate
	// rename proves StopModule returned only after both parent and child exited.
	require.NoError(t, os.Rename(moduleDir, moduleDir+"-stopped"))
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
		if err := os.WriteFile(os.Getenv("DEXUS_CHILD_READY"), []byte("ready"), 0600); err != nil {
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
