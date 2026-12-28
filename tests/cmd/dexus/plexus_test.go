// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package main_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/quardexus/dexus/plexus"
	"github.com/quardexus/dexus/tests/freeports"
	"github.com/stretchr/testify/require"
)

// box is one Dexus as people run it: its own folder, config and process.
type box struct {
	t      *testing.T
	exe    string
	dir    string
	config string
	cmd    *exec.Cmd
}

func build(t *testing.T, dir, name, source string) string {
	t.Helper()
	exe := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	out, err := exec.Command("go", "build", "-o", exe, source).CombinedOutput()
	require.NoError(t, err, string(out))
	return exe
}

func freePort(t *testing.T) int {
	t.Helper()
	port, _ := freeports.Range(t, 1)
	return port
}

// command runs Dexus with a cache folder of its own.
func (b *box) command(args ...string) *exec.Cmd {
	cmd := exec.Command(b.exe, args...)
	cmd.Dir = b.dir
	cache := filepath.Join(b.dir, "cache")
	cmd.Env = append(os.Environ(), "LOCALAPPDATA="+cache, "XDG_CACHE_HOME="+cache, "HOME="+cache)
	return cmd
}

func newBox(t *testing.T, exe, module string) *box {
	t.Helper()
	b := &box{t: t, exe: exe, dir: t.TempDir()}
	b.config = filepath.Join(b.dir, "dexus.yml")
	text := fmt.Sprintf("server:\n  port: %d\n  plexus_listen: 127.0.0.1:%d\n  plexus_dir: %q\n  p2p_data_dir: %q\n  module_lease_dir: %q\n",
		freePort(t), freePort(t), filepath.Join(b.dir, "plexus"), filepath.Join(b.dir, "p2p"), filepath.Join(b.dir, "locks"))
	if module != "" {
		text += fmt.Sprintf("modules:\n  - name: echo\n    version: 1.0.0\n    command: %q\n", module)
	}
	require.NoError(t, os.WriteFile(b.config, []byte(text), 0o600))
	b.start()
	return b
}

func (b *box) start() {
	b.t.Helper()
	b.cmd = b.command("-config", b.config, "-no-tui")
	log, err := os.OpenFile(filepath.Join(b.dir, "log.txt"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(b.t, err)
	b.cmd.Stdout, b.cmd.Stderr = log, log
	require.NoError(b.t, b.cmd.Start())
	b.t.Cleanup(func() { b.kill(); _ = log.Close() })
	require.Eventually(b.t, func() bool { _, err := b.run("status"); return err == nil }, 30*time.Second, 100*time.Millisecond, "the Dexus does not answer")
}

func (b *box) kill() {
	_ = b.cmd.Process.Kill()
	_, _ = b.cmd.Process.Wait()
}

func (b *box) run(args ...string) (string, error) {
	out, err := b.command(append([]string{"-config", b.config, "plexus"}, args...)...).CombinedOutput()
	return string(out), err
}

func (b *box) must(out any, args ...string) {
	b.t.Helper()
	text, err := b.run(args...)
	require.NoError(b.t, err, text)
	if out != nil {
		require.NoError(b.t, json.Unmarshal([]byte(text), out), text)
	}
}

func (b *box) status() plexus.Status {
	b.t.Helper()
	var s plexus.Status
	b.must(&s, "status")
	return s
}

func (b *box) online() int {
	n := 0
	for _, c := range b.status().Contours {
		for _, node := range c.Nodes {
			if node.Online {
				n++
			}
		}
	}
	return n
}

// Two real processes: admission by invitation, a module of the other device,
// a killed process that comes back into its contour.
func TestTwoDexusProcessesShareAContour(t *testing.T) {
	bin := t.TempDir()
	exe := build(t, bin, "dexus", "github.com/quardexus/dexus/cmd/dexus")
	echo := build(t, bin, "echo", filepath.Join("testdata", "echo", "main.go"))
	a, b := newBox(t, exe, ""), newBox(t, exe, echo)

	var founded struct{ Contour string }
	a.must(&founded, "create", "Home", "first")
	var invited struct{ Invite string }
	a.must(&invited, "invite", founded.Contour)
	require.True(t, strings.HasPrefix(invited.Invite, "plexus1:"))
	b.must(nil, "join", invited.Invite, "second")
	require.Eventually(t, func() bool {
		waiting, asking := a.status().Requests, b.status().Joining
		return len(waiting) == 1 && len(asking) == 1 && asking[0].Code != "" && asking[0].Code == waiting[0].Code
	}, 20*time.Second, 100*time.Millisecond, "both devices show the same code")
	a.must(nil, "admit", a.status().Requests[0].ID)
	require.Eventually(t, func() bool { return a.online() == 2 && b.online() == 2 }, 20*time.Second, 100*time.Millisecond)

	other := b.status().ID
	run := func(tool, args string) plexus.IntentState {
		t.Helper()
		var s plexus.IntentState
		a.must(&s, "run", founded.Contour, string(other), tool, args)
		return s
	}
	require.Contains(t, string(run("modules.list", "").Receipt.Result), `"echo"`)
	require.Equal(t, plexus.StateOK, run("modules.start", `{"name":"echo"}`).State)
	require.Eventually(t, func() bool { return strings.Contains(string(run("modules.list", "").Receipt.Result), `"running"`) }, 30*time.Second, 200*time.Millisecond)

	// The process dies and comes back: same contour, same key, nothing to set up.
	b.kill()
	text, err := a.run("run", founded.Contour, string(other), "modules.stop", `{"name":"echo"}`)
	require.NoError(t, err, text)
	require.Contains(t, text, `"state": "open"`, "an order to a dead device is deferred")
	b.start()
	require.Eventually(t, func() bool {
		s := a.status().Contours[0]
		return len(s.Open) == 0 && len(s.Recent) == 2
	}, 60*time.Second, 200*time.Millisecond, "the deferred order is carried out")
	require.Equal(t, other, b.status().ID)

	// Its folder is brought back from an old copy: it notices, waits for its own
	// records and does nothing twice.
	b.kill()
	old := filepath.Join(b.dir, "old")
	require.NoError(t, os.CopyFS(old, os.DirFS(filepath.Join(b.dir, "plexus"))))
	b.start()
	require.Equal(t, plexus.StateOK, run("modules.stop", `{"name":"echo"}`).State)
	b.kill()
	require.NoError(t, os.RemoveAll(filepath.Join(b.dir, "plexus")))
	require.NoError(t, os.CopyFS(filepath.Join(b.dir, "plexus"), os.DirFS(old)))
	marks := 0 // how deep they are differs between systems
	require.NoError(t, filepath.WalkDir(filepath.Join(b.dir, "cache"), func(path string, _ fs.DirEntry, err error) error {
		if strings.HasSuffix(path, ".mark") {
			marks++
		}
		return err
	}))
	require.NotZero(t, marks, "the marks are kept outside of the folder")
	b.start()
	require.Eventually(t, func() bool {
		s := b.status().Contours[0]
		return s.Behind == 0 && len(s.Open) == 0 && len(s.Recent) == 3
	}, 60*time.Second, 200*time.Millisecond, "its own records come back")
	for _, i := range b.status().Contours[0].Recent {
		require.Equal(t, plexus.StateOK, i.State, "what was done stays done, also when the module ended with its Dexus")
	}

	b.must(nil, "leave", founded.Contour)
	require.Empty(t, b.status().Contours)
}

func TestPlexusIsOffUnlessAsked(t *testing.T) {
	bin := t.TempDir()
	exe := build(t, bin, "dexus", "github.com/quardexus/dexus/cmd/dexus")
	dir := t.TempDir()
	config := filepath.Join(dir, "dexus.yml")
	require.NoError(t, os.WriteFile(config, fmt.Appendf(nil, "server:\n  port: %d\n  p2p_data_dir: %q\n", freePort(t), filepath.Join(dir, "p2p")), 0o600))
	b := &box{t: t, exe: exe, dir: dir, config: config}
	b.cmd = b.command("-config", config, "-no-tui")
	require.NoError(t, b.cmd.Start())
	t.Cleanup(b.kill)
	var text string
	require.Eventually(t, func() bool { text, _ = b.run("status"); return strings.Contains(text, "off on this device") }, 30*time.Second, 100*time.Millisecond, text)
	require.NoDirExists(t, filepath.Join(dir, "dexus-data", "plexus"))
}
