// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules_test

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/modules"
	"github.com/quardexus/dexus/tests/freeports"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A module start can take seconds on a slow or loaded machine: the antivirus scans every fresh executable.
const startTimeout = 3 * time.Minute

func setupTestConfig(t *testing.T) *config.Config {
	exPath, err := os.Executable()
	require.NoError(t, err)
	start, end := freeports.Range(t, 11)

	return &config.Config{
		Server: config.ServerConfig{
			Port:          33787,
			InternalStart: start,
			InternalEnd:   end,
		},
		Modules: []config.Module{
			{
				Name:        "test-module",
				Command:     exPath,
				CommandArgs: []string{exPath, "-test.run=^TestManager_HTTPHelper$"},
				WorkDir:     t.TempDir(),
				Autostart:   false,
			},
		},
	}
}

func TestManager_HTTPHelper(t *testing.T) {
	if os.Getenv("DEXUS_INIT_TOKEN") == "" {
		return
	}
	if file := os.Getenv("STARTED_FILE"); file != "" {
		require.NoError(t, os.WriteFile(file, nil, 0o600))
	}
	for gate := os.Getenv("READINESS_GATE"); gate != ""; {
		if _, err := os.Stat(gate); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.NoError(t, http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))
}

func TestManager_StartingUntilPortReady(t *testing.T) {
	for _, stopBeforeReady := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop_before_ready=%v", stopBeforeReady), func(t *testing.T) {
			cfg := setupTestConfig(t)
			gate := filepath.Join(t.TempDir(), "ready")
			manager := modules.NewManager(cfg)
			manager.SetHostEnv(func(string, uint64) map[string]string {
				return map[string]string{"READINESS_GATE": gate}
			})
			require.NoError(t, manager.StartModule("test-module"))
			t.Cleanup(manager.Shutdown)
			require.Eventually(t, func() bool {
				s, err := manager.GetModuleStatus("test-module")
				return err == nil && s.PID != 0
			}, startTimeout, 10*time.Millisecond)
			require.Never(t, func() bool {
				s, err := manager.GetModuleStatus("test-module")
				return err != nil || s.Status != modules.StatusStarting
			}, 350*time.Millisecond, 10*time.Millisecond)
			if stopBeforeReady {
				require.NoError(t, manager.StopModule("test-module"))
			}
			require.NoError(t, os.WriteFile(gate, nil, 0600))
			if stopBeforeReady {
				_, err := manager.GetModuleStatus("test-module")
				require.Error(t, err)
				return
			}
			require.Eventually(t, func() bool {
				s, err := manager.GetModuleStatus("test-module")
				return err == nil && s.Status == modules.StatusRunning
			}, startTimeout, 10*time.Millisecond)
		})
	}
}

func TestManager_StartStopModule(t *testing.T) {
	cfg := setupTestConfig(t)
	manager := modules.NewManager(cfg)
	t.Cleanup(manager.Shutdown)

	err := manager.StartModule("test-module")
	require.NoError(t, err)

	var instance *modules.ModuleSnapshot
	require.Eventually(t, func() bool {
		var err error
		instance, err = manager.GetModuleStatus("test-module")
		if err != nil {
			return false
		}
		return instance.Status == modules.StatusRunning && instance.PID != 0
	}, startTimeout, 50*time.Millisecond)

	assert.NotZero(t, instance.Port)

	err = manager.StopModule("test-module")
	require.NoError(t, err)

	_, err = manager.GetModuleStatus("test-module")
	assert.Error(t, err)
}

func TestManager_SlowStartDoesNotBlockStatusReaders(t *testing.T) {
	cfg := setupTestConfig(t)
	manager := modules.NewManager(cfg)
	hostEnvEntered := make(chan struct{})
	releaseHostEnv := make(chan struct{})
	manager.SetHostEnv(func(string, uint64) map[string]string {
		close(hostEnvEntered)
		<-releaseHostEnv
		return nil
	})

	startDone := make(chan error, 1)
	go func() { startDone <- manager.StartModule("test-module") }()
	select {
	case <-hostEnvEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("start did not reach the blocking host callback")
	}

	readDone := make(chan struct{})
	go func() {
		_ = manager.ListModules()
		close(readDone)
	}()
	select {
	case <-readDone:
		// A slow start for one alias must not freeze status/log readers for
		// every other module in the process.
	case <-time.After(250 * time.Millisecond):
		t.Fatal("status reader was blocked by a slow module start")
	}

	close(releaseHostEnv)
	require.NoError(t, <-startDone)
	t.Cleanup(func() { _ = manager.StopModule("test-module") })
}

func TestManager_ModuleLeaseCoordinatesIndependentEngines(t *testing.T) {
	cfg := setupTestConfig(t)
	leaseRoot := filepath.Join(t.TempDir(), "portable-runtime", "locks")
	cfg.Server.ModuleLeaseDir = leaseRoot
	first := modules.NewManager(cfg)
	second := modules.NewManager(cfg)
	t.Cleanup(first.Shutdown)
	t.Cleanup(second.Shutdown)

	require.NoError(t, first.StartModule("test-module"))
	require.Eventually(t, func() bool {
		instance, err := first.GetModuleStatus("test-module")
		return err == nil && instance.Status == modules.StatusRunning
	}, startTimeout, 50*time.Millisecond)
	leases, err := filepath.Glob(filepath.Join(leaseRoot, "*.lock"))
	require.NoError(t, err)
	require.Len(t, leases, 1)
	require.NoDirExists(t, filepath.Join(filepath.Dir(cfg.Modules[0].WorkDir), ".dexus-locks"))

	err = second.StartModule("test-module")
	require.ErrorIs(t, err, modules.ErrModuleLeaseHeld)
	_, err = second.AcquireModuleRemovalLease("test-module")
	require.ErrorIs(t, err, modules.ErrModuleLeaseHeld)

	require.NoError(t, first.StopModule("test-module"))
	removalLease, err := second.AcquireModuleRemovalLease("test-module")
	require.NoError(t, err)
	require.NotNil(t, removalLease)
	require.ErrorIs(t, first.StartModule("test-module"), modules.ErrModuleLeaseHeld)
	require.NoError(t, removalLease.Close())

	require.NoError(t, first.StartModule("test-module"))
	require.Eventually(t, func() bool {
		instance, err := first.GetModuleStatus("test-module")
		return err == nil && instance.Status == modules.StatusRunning
	}, startTimeout, 50*time.Millisecond)
}

func TestManager_LaunchValidatorRunsBeforeNativeProcessStart(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	cfg := setupTestConfig(t)
	manager := modules.NewManager(cfg)
	manager.SetHostEnv(func(string, uint64) map[string]string { return map[string]string{"STARTED_FILE": started} })
	t.Cleanup(manager.Shutdown)
	validated := make(chan string, 1)
	manager.SetLaunchValidator(func(name string) error {
		validated <- name
		return errors.New("payload continuity check failed")
	})

	require.NoError(t, manager.StartModule("test-module"))
	select {
	case name := <-validated:
		assert.Equal(t, "test-module", name)
	case <-time.After(2 * time.Second):
		t.Fatal("native launch validator was not called")
	}
	require.Eventually(t, func() bool {
		instance, err := manager.GetModuleStatus("test-module")
		return err == nil && instance.Status == modules.StatusError
	}, startTimeout, 20*time.Millisecond)
	require.NoFileExists(t, started, "the refused program ran")
	// The same program without the refusal leaves the file.
	manager.SetLaunchValidator(nil)
	require.NoError(t, manager.StartModule("test-module"))
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, startTimeout, 20*time.Millisecond)
}

func TestManager_WebOnlyModuleHonorsLaunchValidator(t *testing.T) {
	cfg := setupTestConfig(t)
	cfg.Modules[0].Command = ""
	cfg.Modules[0].CommandArgs = nil
	manager := modules.NewManager(cfg)
	t.Cleanup(manager.Shutdown)
	called := make(chan struct{}, 1)
	manager.SetLaunchValidator(func(string) error {
		called <- struct{}{}
		return errors.New("required package is missing")
	})

	require.ErrorContains(t, manager.StartModule("test-module"), "required package is missing")
	_, err := manager.GetModuleStatus("test-module")
	require.Error(t, err)
	select {
	case <-called:
	default:
		t.Fatal("web-only module bypassed launch validation")
	}
}

func TestManager_Autostart(t *testing.T) {
	cfg := setupTestConfig(t)
	cfg.Modules[0].Autostart = true
	manager := modules.NewManager(cfg)
	t.Cleanup(manager.Shutdown)

	manager.StartAutoStartModules()

	var instance *modules.ModuleSnapshot
	require.Eventually(t, func() bool {
		var err error
		instance, err = manager.GetModuleStatus("test-module")
		if err != nil {
			return false
		}
		return instance.Status == modules.StatusRunning
	}, startTimeout, 50*time.Millisecond)
}

func TestManager_PortAllocation(t *testing.T) {
	cfg := setupTestConfig(t)
	port, _ := freeports.Range(t, 1)
	cfg.Server.InternalStart, cfg.Server.InternalEnd = port, port
	manager := modules.NewManager(cfg)
	t.Cleanup(manager.Shutdown)

	err := manager.StartModule("test-module")
	require.NoError(t, err)

	var instance1 *modules.ModuleSnapshot
	require.Eventually(t, func() bool {
		var err error
		instance1, err = manager.GetModuleStatus("test-module")
		if err != nil {
			return false
		}
		return instance1.Status == modules.StatusRunning && instance1.Port != 0
	}, startTimeout, 50*time.Millisecond)

	assert.Equal(t, port, instance1.Port)

	secondModule := cfg.Modules[0]
	secondModule.Name = "test-module-2"
	secondModule.WorkDir = t.TempDir()
	cfg.Modules = append(cfg.Modules, secondModule)
	err = manager.StartModule("test-module-2")
	assert.Error(t, err)

	err = manager.StopModule("test-module")
	require.NoError(t, err)
}

// A port held on loopback must be skipped: on Windows the wildcard address can
// be bound beside it.
func TestManager_SkipsPortsHeldOnLoopback(t *testing.T) {
	cfg := setupTestConfig(t)
	taken, end := freeports.Range(t, 3)
	squatter, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(taken)))
	require.NoError(t, err)
	defer squatter.Close()

	// Make the squatted port the only candidate the scan would reach first.
	cfg.Server.InternalStart, cfg.Server.InternalEnd = taken, end
	manager := modules.NewManager(cfg)

	require.NoError(t, manager.StartModule("test-module"))
	t.Cleanup(func() { _ = manager.StopModule("test-module") })

	var instance *modules.ModuleSnapshot
	require.Eventually(t, func() bool {
		instance, err = manager.GetModuleStatus("test-module")
		return err == nil && instance.Port != 0
	}, startTimeout, 50*time.Millisecond)

	assert.NotEqual(t, taken, instance.Port, "allocated a port another process holds on loopback")
	assert.GreaterOrEqual(t, instance.Port, taken+1)
	assert.LessOrEqual(t, instance.Port, taken+2)
}

// A restart must not immediately reissue the port just released: the OS can
// still hold it in TIME_WAIT. The scan resumes from a cursor instead of
// restarting at the bottom of the range.
func TestManager_DoesNotReissueTheJustFreedPort(t *testing.T) {
	cfg := setupTestConfig(t)
	manager := modules.NewManager(cfg)
	t.Cleanup(manager.Shutdown)

	require.NoError(t, manager.StartModule("test-module"))
	var first *modules.ModuleSnapshot
	require.Eventually(t, func() bool {
		var err error
		first, err = manager.GetModuleStatus("test-module")
		return err == nil && first.Port != 0
	}, startTimeout, 50*time.Millisecond)
	require.NoError(t, manager.StopModule("test-module"))

	require.NoError(t, manager.StartModule("test-module"))
	t.Cleanup(func() { _ = manager.StopModule("test-module") })
	var second *modules.ModuleSnapshot
	require.Eventually(t, func() bool {
		var err error
		second, err = manager.GetModuleStatus("test-module")
		return err == nil && second.Port != 0
	}, startTimeout, 50*time.Millisecond)

	assert.NotEqual(t, first.Port, second.Port, "reissued the port freed a moment ago")
}

// An empty range must not degrade into net.Listen(":0"): PORT=0 reaches the
// module, the engine reports no port, and the shell then treats a native module
// as web-only.
func TestManager_ClampsAnEmptyPortRange(t *testing.T) {
	cfg := setupTestConfig(t)
	cfg.Server.InternalStart = 0
	cfg.Server.InternalEnd = 0
	manager := modules.NewManager(cfg)

	require.NoError(t, manager.StartModule("test-module"))
	t.Cleanup(func() { _ = manager.StopModule("test-module") })

	var instance *modules.ModuleSnapshot
	require.Eventually(t, func() bool {
		var err error
		instance, err = manager.GetModuleStatus("test-module")
		return err == nil && instance.Status == modules.StatusRunning
	}, startTimeout, 50*time.Millisecond)

	assert.GreaterOrEqual(t, instance.Port, 34000)
	assert.LessOrEqual(t, instance.Port, 34999)
}

func TestManager_PassesAliasScopedArgsEnvironmentAndSecrets(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.LoadFromFile(filepath.Join(dir, "dexus.yml"))
	require.NoError(t, err)
	cfg.Server.InternalStart, cfg.Server.InternalEnd = freeports.Range(t, 11)
	executable, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, cfg.AddModule(config.Module{Name: "profile-test", Command: executable}))

	outputPath := filepath.Join(dir, "child.json")
	secret := "write-only-value"
	require.NoError(t, cfg.UpdateModuleRuntime("profile-test", config.ModuleRuntimeUpdate{
		Command: executable,
		Args:    []string{"--flag", "value with spaces", "${APP_NAME}"},
		Env: map[string]string{
			"GO_WANT_DEXUS_PROFILE_HELPER": "1",
			"PROFILE_OUTPUT":               outputPath,
			"PROFILE_VISIBLE":              "${APP_NAME}:${PORT}",
		},
		SecretEnv: map[string]*string{"PROFILE_SECRET": &secret},
	}))
	// Keep the test executable and its test selector as exact argv entries.
	cfg.Modules[0].CommandArgs = []string{executable, "-test.run=TestManager_LaunchProfileHelper", "--"}

	manager := modules.NewManager(cfg)
	manager.SetHostEnv(func(module string, generation uint64) map[string]string {
		return map[string]string{
			"HOST_MODULE_NAME":    module,
			"HOST_PROCESS_TOKEN":  fmt.Sprintf("process-token-%d", generation),
			"HOST_GENERATION_TAG": fmt.Sprintf("generation-%d", generation),
			"PROFILE_VISIBLE":     "host-wins",
			"PORT":                "must-not-win",
		}
	})
	require.NoError(t, manager.StartModule("profile-test"))
	t.Cleanup(manager.Shutdown)

	var record launchProfileRecord
	require.Eventually(t, func() bool {
		data, readErr := os.ReadFile(outputPath)
		if readErr != nil {
			return false
		}
		return json.Unmarshal(data, &record) == nil
	}, startTimeout, 50*time.Millisecond)
	assert.Equal(t, []string{"--flag", "value with spaces", "profile-test"}, record.Args)
	assert.Equal(t, secret, record.Secret)
	assert.Equal(t, "host-wins", record.Visible)
	assert.NotEmpty(t, record.Port)
	assert.Equal(t, "profile-test", record.HostModule)
	assert.Equal(t, "process-token-1", record.ProcessToken)
	assert.Equal(t, "generation-1", record.GenerationTag)

	require.NoError(t, manager.StopModule("profile-test"))
}

// lockedSecrets is a store of the host that cannot open anything now.
type lockedSecrets struct{}

func (lockedSecrets) Names(string) []string { return []string{"TOKEN"} }
func (lockedSecrets) Values(string) (map[string]string, error) {
	return nil, errors.New("TOKEN is locked")
}
func (lockedSecrets) Change(string, map[string]*string) error { return nil }
func (lockedSecrets) Forget(string) error                     { return nil }

func TestManager_StartsWithoutLockedSecretsAndSaysSo(t *testing.T) {
	cfg, err := config.Load(filepath.Join(t.TempDir(), "dexus.yml"), lockedSecrets{})
	require.NoError(t, err)
	cfg.Server.InternalStart, cfg.Server.InternalEnd = freeports.Range(t, 11)
	executable, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, cfg.AddModule(config.Module{Name: "demo", Command: executable, CommandArgs: []string{executable, "-test.run=^$"}}))
	manager := modules.NewManager(cfg)
	t.Cleanup(manager.Shutdown)
	require.NoError(t, manager.StartModule("demo"))
	module, err := manager.GetModuleStatus("demo")
	require.NoError(t, err)
	assert.Contains(t, strings.Join(module.LogLines, "\n"), "TOKEN is locked")
}

// The literals below are the whole cross-repository contract for the init
// channel. Every receiver pins the same two strings in its own tests
// (including modules built outside this repository), so
// a rename on one side fails a test instead of silently disabling the check.
const (
	initTokenEnv    = "DEXUS_INIT_TOKEN"
	initTokenHeader = "X-Dexus-Init-Token"
)

// TestManager_SignsInitWithPerStartSecret runs the whole handshake for real: the
// engine starts a module, the module reads the secret from its environment and
// verifies the header the engine signs POST /_dexus/init with. The decoys prove
// the secret cannot be shadowed by a launch profile or by the embedding host.
func TestManager_SignsInitWithPerStartSecret(t *testing.T) {
	dir := t.TempDir()
	cfg, err := config.LoadFromFile(filepath.Join(dir, "dexus.yml"))
	require.NoError(t, err)
	cfg.Server.InternalStart, cfg.Server.InternalEnd = freeports.Range(t, 11)
	executable, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, cfg.AddModule(config.Module{
		Name:    "init-test",
		Command: executable,
		// initModule only fires for a module that has parameters.
		Parameters: map[string]interface{}{"marker": "delivered"},
	}))

	outputPath := filepath.Join(dir, "init.json")
	require.NoError(t, cfg.UpdateModuleRuntime("init-test", config.ModuleRuntimeUpdate{
		Command:    executable,
		Parameters: map[string]interface{}{"marker": "delivered"},
		Env: map[string]string{
			"GO_WANT_DEXUS_INIT_HELPER": "1",
			"INIT_OUTPUT":               outputPath,
			initTokenEnv:                "profile-must-not-win",
		},
	}))
	cfg.Modules[0].CommandArgs = []string{executable, "-test.run=TestManager_InitTokenHelper", "--"}

	manager := modules.NewManager(cfg)
	manager.SetTUIMode(true)
	manager.SetHostEnv(func(module string, generation uint64) map[string]string {
		return map[string]string{initTokenEnv: "host-must-not-win"}
	})
	require.NoError(t, manager.StartModule("init-test"))
	t.Cleanup(manager.Shutdown)

	var record initHandshakeRecord
	require.Eventually(t, func() bool {
		data, readErr := os.ReadFile(outputPath)
		if readErr != nil {
			return false
		}
		return json.Unmarshal(data, &record) == nil
	}, startTimeout, 100*time.Millisecond, "the module never received an init request")

	assert.True(t, record.Authenticated, "the init request must carry a header matching the module's environment secret")
	assert.Equal(t, "delivered", record.Marker, "parameters must still reach the module")
	assert.Equal(t, 64, record.SecretLength, "a 32-byte secret in hex")
	assert.False(t, record.SecretOverridden, "neither the launch profile nor the host may shadow the secret")
	assert.Zero(t, record.Unauthenticated, "no unauthenticated init request reached the module")

	require.NoError(t, manager.StopModule("init-test"))
}

// initHandshakeRecord deliberately carries facts about the secret and never the
// secret itself.
type initHandshakeRecord struct {
	Authenticated    bool   `json:"authenticated"`
	Marker           string `json:"marker"`
	SecretLength     int    `json:"secret_length"`
	SecretOverridden bool   `json:"secret_overridden"`
	Unauthenticated  int    `json:"unauthenticated"`
}

// TestManager_InitTokenHelper is not a test: the engine starts this binary as a
// module (see TestManager_SignsInitWithPerStartSecret) and this is the module
// half of the handshake.
func TestManager_InitTokenHelper(t *testing.T) {
	if os.Getenv("GO_WANT_DEXUS_INIT_HELPER") != "1" {
		return
	}
	secret := os.Getenv(initTokenEnv)
	port := os.Getenv("PORT")
	if secret == "" || port == "" {
		os.Exit(3)
	}
	record := initHandshakeRecord{
		SecretLength:     len(secret),
		SecretOverridden: secret == "profile-must-not-win" || secret == "host-must-not-win",
	}

	done := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /_dexus/init", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get(initTokenHeader)), []byte(secret)) != 1 {
			record.Unauthenticated++
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var params struct {
			Marker string `json:"marker"`
		}
		_ = json.NewDecoder(r.Body).Decode(&params)
		record.Authenticated = true
		record.Marker = params.Marker
		w.WriteHeader(http.StatusOK)
		data, err := json.Marshal(record)
		if err == nil {
			err = os.WriteFile(os.Getenv("INIT_OUTPUT"), data, 0600)
		}
		if err != nil {
			os.Exit(2)
		}
		close(done)
	})
	server := &http.Server{Addr: "127.0.0.1:" + port, Handler: mux}
	go func() { _ = server.ListenAndServe() }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		os.Exit(4)
	}
	// Stay alive until the manager stops us: an early exit would drop the
	// instance from the manager while the parent is still reading.
	time.Sleep(30 * time.Second)
	os.Exit(0)
}

type launchProfileRecord struct {
	Args          []string `json:"args"`
	Visible       string   `json:"visible"`
	Secret        string   `json:"secret"`
	Port          string   `json:"port"`
	HostModule    string   `json:"host_module"`
	ProcessToken  string   `json:"process_token"`
	GenerationTag string   `json:"generation_tag"`
}

func TestManager_LaunchProfileHelper(t *testing.T) {
	if os.Getenv("GO_WANT_DEXUS_PROFILE_HELPER") != "1" {
		return
	}
	separator := -1
	for i, arg := range os.Args {
		if arg == "--" {
			separator = i
			break
		}
	}
	args := []string{}
	if separator >= 0 {
		args = append(args, os.Args[separator+1:]...)
	}
	record := launchProfileRecord{
		Args: args, Visible: os.Getenv("PROFILE_VISIBLE"),
		Secret: os.Getenv("PROFILE_SECRET"), Port: os.Getenv("PORT"),
		HostModule:    os.Getenv("HOST_MODULE_NAME"),
		ProcessToken:  os.Getenv("HOST_PROCESS_TOKEN"),
		GenerationTag: os.Getenv("HOST_GENERATION_TAG"),
	}
	data, err := json.Marshal(record)
	if err == nil {
		err = os.WriteFile(os.Getenv("PROFILE_OUTPUT"), data, 0600)
	}
	if err != nil {
		os.Exit(2)
	}
	time.Sleep(30 * time.Second)
	os.Exit(0)
}
