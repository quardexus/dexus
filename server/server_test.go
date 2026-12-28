// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package server_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quardexus/dexus/consolekit"
	"github.com/quardexus/dexus/server"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewFromFileWithP2PDataDirKeepsP2PStateOutOfWorkingDirectory(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "protected", "dexus.yml")
	p2pDataDir := filepath.Join(root, "hostdata", "runtime", "dexus", "p2p")

	srv, err := server.NewFromFileWithP2PDataDir(configPath, p2pDataDir)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodGet, "/v1/p2p/status", nil)
	response := httptest.NewRecorder()
	srv.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.FileExists(t, filepath.Join(p2pDataDir, "identity.json"))

	configBytes, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Contains(t, string(configBytes), p2pDataDir)
}

func TestNewFromFileWithRuntimePathsRejectsRelativeStorage(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "dexus.yml")
	_, err := server.NewFromFileWithRuntimePaths(configPath, server.RuntimePaths{P2PDataDir: "relative-p2p"})
	require.ErrorContains(t, err, "must be absolute")

	_, err = server.NewFromFileWithRuntimePaths(configPath, server.RuntimePaths{
		P2PDataDir: filepath.Join(t.TempDir(), "p2p"), ModuleLeaseDir: "relative-locks",
	})
	require.ErrorContains(t, err, "must be absolute")
}

func TestModuleConfigKeepsSecretsWriteOnlyAndProfilesAcrossPackageUpdates(t *testing.T) {
	srv, err := server.NewFromFile(filepath.Join(t.TempDir(), "dexus.yml"))
	require.NoError(t, err)
	require.NoError(t, srv.RegisterModule("example-service", "1.0.0", "example-service.exe", "", false, true))

	secret := "first-secret"
	require.NoError(t, srv.SetModuleConfig("example-service", server.ModuleConfig{
		Command: "example-service.exe", Version: "1.0.0", Frontend: true,
		Args: []string{"-config", `C:\configs\example-service.json`},
		Env:  map[string]string{"SERVICE_MODE": "local"},
		SecretEnv: map[string]*string{
			"SERVICE_TOKEN": &secret,
		},
		Parameters: map[string]interface{}{},
	}))

	got, err := srv.GetModuleConfig("example-service")
	require.NoError(t, err)
	assert.Equal(t, []string{"-config", `C:\configs\example-service.json`}, got.Args)
	assert.Equal(t, map[string]string{"SERVICE_MODE": "local"}, got.Env)
	assert.Equal(t, []string{"SERVICE_TOKEN"}, got.SecretEnvKeys)
	assert.Nil(t, got.SecretEnv)

	rotated := "rotated-secret"
	require.NoError(t, srv.SetModuleConfig("example-service", server.ModuleConfig{
		Command: "example-service.exe", Version: "1.0.0", Frontend: true,
		SecretEnv:  map[string]*string{"SERVICE_TOKEN": &rotated},
		Parameters: map[string]interface{}{},
	}))

	// A package update omits host-owned launch fields and therefore preserves
	// the profile associated with the exact app alias.
	require.NoError(t, srv.SetModuleConfig("example-service", server.ModuleConfig{
		Command: "example-service-v2.exe", Version: "2.0.0", Frontend: true,
		Parameters: map[string]interface{}{},
	}))
	got, err = srv.GetModuleConfig("example-service")
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", got.Version)
	assert.Equal(t, []string{"-config", `C:\configs\example-service.json`}, got.Args)
	assert.Equal(t, map[string]string{"SERVICE_MODE": "local"}, got.Env)
	assert.Equal(t, []string{"SERVICE_TOKEN"}, got.SecretEnvKeys)
}

func TestModuleConsoleIsOptionalAndUsesCompiledLaunchValidator(t *testing.T) {
	temp := t.TempDir()
	helperSource := filepath.Join(temp, "console-helper.go")
	helperCode := `package main
import ("fmt"; "os"; "net/http")
func main() {
	for _, arg := range os.Args[1:] {
		if arg == "--console" {
			fmt.Printf("console=%s renderer=%s port=%s", os.Getenv("DEXUS_CONSOLE"), os.Getenv("DEXUS_RENDERER"), os.Getenv("PORT"))
			return
		}
	}
	_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter,r *http.Request){w.WriteHeader(200)}))
}`
	require.NoError(t, os.WriteFile(helperSource, []byte(helperCode), 0600))
	helperBinary := filepath.Join(temp, "console-helper")
	if runtime.GOOS == "windows" {
		helperBinary += ".exe"
	}
	build := exec.Command("go", "build", "-o", helperBinary, helperSource)
	build.Dir = temp
	output, err := build.CombinedOutput()
	require.NoError(t, err, string(output))

	srv, err := server.NewFromFile(freePortsConfig(t, temp))
	require.NoError(t, err)
	require.NoError(t, srv.RegisterModule("plain", "1.0.0", helperBinary, temp, false, false))
	_, err = srv.ModuleConsole("plain")
	assert.ErrorContains(t, err, "does not provide a CLI")

	declaration := &consolekit.Declaration{
		Schema: consolekit.SchemaVersion, Mode: consolekit.ModeNative,
		Renderer: consolekit.RendererPseudographic, Args: []string{"--console"},
	}
	require.NoError(t, srv.RegisterModuleWithConsole("interactive", "1.0.0", helperBinary, temp, false, false, declaration))
	var validations atomic.Int32
	srv.SetLaunchValidator(func(name string) error {
		if name == "interactive" {
			validations.Add(1)
		}
		return nil
	})
	require.NoError(t, srv.StartModule("interactive"))
	t.Cleanup(func() { _ = srv.StopModule("interactive") })
	require.Eventually(t, func() bool {
		for _, module := range srv.ListModules() {
			if module.Name == "interactive" {
				return module.Status == "running" && module.Port > 0
			}
		}
		return false
	}, startTimeout, 25*time.Millisecond)

	process, err := srv.ModuleConsole("interactive")
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	process.SetStdout(&stdout)
	process.SetStderr(&stderr)
	require.NoError(t, process.Run(), stderr.String())
	assert.Contains(t, stdout.String(), "console=1")
	assert.Contains(t, stdout.String(), "renderer=pseudographic")
	assert.Contains(t, stdout.String(), "port=")
	assert.GreaterOrEqual(t, validations.Load(), int32(2), fmt.Sprint(validations.Load()))

	reloaded, err := server.NewFromFile(filepath.Join(temp, "dexus.yml"))
	require.NoError(t, err)
	var persisted *consolekit.Declaration
	for _, module := range reloaded.ListModules() {
		if module.Name == "interactive" {
			persisted = module.Console
		}
	}
	require.NotNil(t, persisted)
	assert.True(t, persisted.Interactive())
	assert.Equal(t, []string{"--console"}, persisted.Args)

	require.NoError(t, srv.SetModuleConsole("interactive", nil))
	_, err = srv.ModuleConsole("interactive")
	assert.ErrorContains(t, err, "does not provide a CLI")
}
