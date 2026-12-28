// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/modules"
	"github.com/quardexus/dexus/tests/freeports"
	"github.com/stretchr/testify/require"
)

const commandPathHelperEnv = "GO_WANT_DEXUS_COMMAND_PATH_HELPER"

type commandPathRecord struct {
	Args       []string `json:"args"`
	Executable string   `json:"executable"`
	WorkDir    string   `json:"workdir"`
}

// Run the real managed child through the same scalar command registration used
// for installed packages. Copying this test executable avoids a shell, compiler
// subprocess or installed runtime dependency in the fixture.
func TestManager_CommandPathAndArgumentBoundaries(t *testing.T) {
	for _, name := range []string{"scalar_absolute", "scalar_expanded_absolute", "explicit_argv", "legacy_scalar_tokens"} {
		t.Run(name, func(t *testing.T) {
			workDir := filepath.Join(t.TempDir(), "Application Support", "package")
			require.NoError(t, os.MkdirAll(filepath.Join(workDir, "bin"), 0755))
			filename := "native helper"
			if name == "legacy_scalar_tokens" {
				filename = "native-helper"
			}
			if runtime.GOOS == "windows" {
				filename += ".exe"
			}
			executable := filepath.Join(workDir, "bin", filename)
			source, err := os.Executable()
			require.NoError(t, err)
			copyCommandPathExecutable(t, source, executable)

			selector := "-test.run=^TestManager_CommandPathHelper$"
			module := config.Module{Name: "command-path", Command: executable, WorkDir: workDir}
			profileArgs := []string{selector, "--", "profile value", "${APP_NAME}", "${PORT}"}
			wantArgs := []string{"profile value", module.Name}
			switch name {
			case "scalar_expanded_absolute":
				module.Command = filepath.Join("${APP_DIR}", "bin", filename)
			case "explicit_argv":
				// Explicit argv wins even when the scalar command is different;
				// neither quoted-looking values nor empty args may be split.
				module.Command = "unused-scalar-command --not-executed"
				module.CommandArgs = []string{executable, selector, "--", "command value", "", `"literal quotes"`}
				profileArgs = []string{"profile value", "${APP_NAME}", "${PORT}"}
				wantArgs = append([]string{"command value", "", `"literal quotes"`}, wantArgs...)
			case "legacy_scalar_tokens":
				// Legacy scalar commands keep whitespace tokenization, not shell
				// quoting, expansion or evaluation. Relative commands stay rooted
				// in WorkDir even when that directory itself contains spaces.
				module.Command = filepath.Join("bin", filename) + " " + selector + " -- legacy\targument \"quoted value\" literal;value $(value)"
				profileArgs = []string{"profile value", "${APP_NAME}", "${PORT}"}
				wantArgs = append([]string{"legacy", "argument", `"quoted`, `value"`, "literal;value", "$(value)"}, wantArgs...)
			}
			start, end := freeports.Range(t, 11)
			cfg := &config.Config{
				Server:  config.ServerConfig{InternalStart: start, InternalEnd: end},
				Modules: []config.Module{module},
				LaunchProfiles: map[string]config.LaunchProfile{
					module.Name: {Args: profileArgs},
				},
			}
			manager := modules.NewManager(cfg)
			manager.SetHostEnv(func(string, uint64) map[string]string {
				return map[string]string{commandPathHelperEnv: "1"}
			})
			t.Cleanup(manager.Shutdown)
			require.NoError(t, manager.StartModule(module.Name))
			var started *modules.ModuleSnapshot
			require.Eventually(t, func() bool {
				var err error
				started, err = manager.GetModuleStatus(module.Name)
				return err == nil && started.Status == modules.StatusRunning && started.PID != 0
			}, startTimeout, 20*time.Millisecond, "managed executable did not become ready")
			client := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}}
			defer client.CloseIdleConnections()
			response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", started.Port))
			require.NoError(t, err)
			defer response.Body.Close()
			require.Equal(t, http.StatusOK, response.StatusCode)
			var record commandPathRecord
			require.NoError(t, json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&record))
			require.Equal(t, append(wantArgs, fmt.Sprint(started.Port)), record.Args)
			// macOS may canonicalize /var to /private/var in the child; compare
			// file identity rather than assuming identical path spellings.
			wantFile, err := os.Stat(executable)
			require.NoError(t, err)
			gotFile, err := os.Stat(record.Executable)
			require.NoError(t, err)
			require.True(t, os.SameFile(wantFile, gotFile), "wrong executable launched")
			wantDir, err := os.Stat(workDir)
			require.NoError(t, err)
			gotDir, err := os.Stat(record.WorkDir)
			require.NoError(t, err)
			require.True(t, os.SameFile(wantDir, gotDir), "wrong working directory")
			require.NoError(t, manager.StopModule(module.Name))
		})
	}
}

func copyCommandPathExecutable(t *testing.T, source, destination string) {
	t.Helper()
	in, err := os.Open(source)
	require.NoError(t, err)
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	require.NoError(t, err)
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	require.NoError(t, copyErr)
	require.NoError(t, closeErr)
}

func TestManager_CommandPathHelper(t *testing.T) {
	if os.Getenv(commandPathHelperEnv) != "1" {
		return
	}
	var args []string
	for i, arg := range os.Args {
		if arg == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	executable, err := os.Executable()
	require.NoError(t, err)
	workDir, err := os.Getwd()
	require.NoError(t, err)
	record := commandPathRecord{Args: args, Executable: executable, WorkDir: workDir}
	require.NoError(t, http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(record)
	})))
}
