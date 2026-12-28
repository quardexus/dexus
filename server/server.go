// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package server exposes a public API for embedding the Dexus engine into
// other Go programs. All internal packages remain encapsulated behind this
// facade so importers never need to reference dexus/internal/*.
package server

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/quardexus/dexus/consolekit"
	"github.com/quardexus/dexus/dockerclient"
	"github.com/quardexus/dexus/internal/api"
	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/modules"
	"github.com/quardexus/dexus/internal/version"
)

// ModuleInfo is the public view of a module's runtime state.
type ModuleInfo struct {
	Name       string                  `json:"name"`
	Version    string                  `json:"version,omitempty"`
	Status     string                  `json:"status"`
	Port       int                     `json:"port,omitempty"`
	PID        int                     `json:"pid,omitempty"`
	StartTime  *time.Time              `json:"start_time,omitempty"`
	LastError  string                  `json:"last_error,omitempty"`
	Autostart  bool                    `json:"autostart"`
	Frontend   bool                    `json:"frontend,omitempty"`
	Console    *consolekit.Declaration `json:"console,omitempty"`
	Command    string                  `json:"command,omitempty"`
	Args       []string                `json:"args,omitempty"`
	WorkDir    string                  `json:"workdir,omitempty"`
	Parameters map[string]interface{}  `json:"parameters,omitempty"`
}

// Server wraps the internal Dexus API server and exposes it publicly.
type Server struct {
	inner *api.Server
	cfg   *config.Config
}

// New creates a Server from an already-loaded *config.Config. Only this module can
// call it; others use NewFromFile.
func New(cfg *config.Config) *Server {
	value := &Server{
		inner: api.NewServer(cfg),
		cfg:   cfg,
	}
	if os.Getenv("DEXUS_CONSOLE") == "1" {
		value.SetConsoleMode(true)
	}
	return value
}

// NewFromFile loads config from a YAML file at path and creates a Server.
// If path is empty or the file does not exist, a default config is created.
func NewFromFile(path string) (*Server, error) { return NewFromFileWithSecrets(path, nil) }

// SecretStore keeps the secret environment variables of the modules in place of
// the owner-only file beside the configuration, for a host that can seal them.
type SecretStore = config.Secrets

// NewFromFileWithSecrets is NewFromFile with the secrets kept by the host.
func NewFromFileWithSecrets(path string, secrets SecretStore) (*Server, error) {
	if path == "" {
		path = config.DefaultConfigFile
	}
	cfg, err := config.Load(path, secrets)
	if err != nil {
		return nil, err
	}
	return New(cfg), nil
}

// NewFromFileWithP2PDataDir loads a configuration while pinning all embedded
// P2P state to dataDir. Embedders with a portable storage contract should use
// this constructor instead of relying on Dexus's process-CWD fallback.
func NewFromFileWithP2PDataDir(path, dataDir string) (*Server, error) {
	return NewFromFileWithRuntimePaths(path, RuntimePaths{P2PDataDir: dataDir})
}

// RuntimePaths lets an embedding host keep Dexus-owned runtime artifacts in
// its own storage namespace even when registered modules use external working
// directories.
type RuntimePaths struct {
	P2PDataDir     string
	ModuleLeaseDir string
	Secrets        SecretStore // nil: the file beside the configuration
}

// NewFromFileWithRuntimePaths loads a configuration and pins the supplied
// Dexus-owned runtime paths before the engine or module manager can use them.
func NewFromFileWithRuntimePaths(path string, paths RuntimePaths) (*Server, error) {
	if path == "" {
		path = config.DefaultConfigFile
	}
	if strings.TrimSpace(paths.P2PDataDir) == "" {
		return nil, fmt.Errorf("P2P data directory is empty")
	}
	if !filepath.IsAbs(paths.P2PDataDir) {
		return nil, fmt.Errorf("P2P data directory must be absolute")
	}
	if strings.TrimSpace(paths.ModuleLeaseDir) != "" && !filepath.IsAbs(paths.ModuleLeaseDir) {
		return nil, fmt.Errorf("module lease directory must be absolute")
	}
	cfg, err := config.Load(path, paths.Secrets)
	if err != nil {
		return nil, err
	}
	cfg.Server.P2PDataDir = filepath.Clean(paths.P2PDataDir)
	if strings.TrimSpace(paths.ModuleLeaseDir) != "" {
		cfg.Server.ModuleLeaseDir = filepath.Clean(paths.ModuleLeaseDir)
	}
	if err := cfg.SaveToFile(path); err != nil {
		return nil, fmt.Errorf("persist P2P data directory: %w", err)
	}
	return New(cfg), nil
}

// NewWithDefaults creates a Server with an in-memory default config at port.
func NewWithDefaults(port int) *Server {
	cfg := &config.Config{
		Server: config.ServerConfig{
			Port:          port,
			InternalStart: 34000,
			InternalEnd:   34999,
			InternalPortRange: config.PortRange{
				Start: 34000,
				End:   34999,
			},
		},
	}
	return New(cfg)
}

// StartAutoStart launches modules flagged with autostart: true.
func (s *Server) StartAutoStart() {
	s.inner.StartAutoStart()
}

// SetConsoleMode suppresses direct module-manager log writes and the access log
// while a terminal UI owns the screen. Captured per-module log rings remain available.
func (s *Server) SetConsoleMode(enabled bool) {
	s.inner.GetManager().SetTUIMode(enabled)
	s.inner.MuteConsole(enabled)
}

// SetHostEnv injects per-process environment values into native modules. The
// provider is evaluated on every start with a monotonically increasing
// generation and its values are never persisted.
func (s *Server) SetHostEnv(provider func(module string, generation uint64) map[string]string) {
	s.inner.GetManager().SetHostEnv(provider)
}

// HideEnvironment keeps variables of the host out of modules and their consoles; running modules keep theirs.
func (s *Server) HideEnvironment(names ...string) {
	s.inner.GetManager().HideEnvironment(names...)
}

// SetLaunchValidator installs an embedding-host check immediately before
// each module start. Returning an error prevents a native process from being
// created or a web-only module from entering the running state.
func (s *Server) SetLaunchValidator(validator func(module string) error) {
	s.inner.GetManager().SetLaunchValidator(validator)
}

// SetContainerArchiveVerifier installs the embedding host's check for module
// image archives. Dexus snapshots each archive, confirms its SHA-256 against
// the module contract and passes the snapshot to verifier before docker load.
// Container modules refuse to start until a verifier is installed.
func (s *Server) SetContainerArchiveVerifier(verifier dockerclient.ArchiveVerifier) {
	s.inner.GetManager().SetContainerArchiveVerifier(verifier)
}

// ServeHTTP makes the server a standard http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.inner.ServeHTTP(w, r)
}

// DexusVersion reports the embedded Dexus engine release (baked in at build time via internal/version ldflags).
func DexusVersion() string {
	return version.Version
}

// Shutdown stops all running modules: on Linux and macOS each is asked to end and
// killed two seconds later, on Windows it ends at once. It is final: later starts are refused.
func (s *Server) Shutdown() {
	s.inner.Shutdown()
}

// ModuleShutdownTimeout is the maximum concurrent native/container stop
// budget of tracked instances; it does not include host persistence overhead.
func (s *Server) ModuleShutdownTimeout() time.Duration {
	return s.inner.GetManager().ModuleShutdownTimeout()
}

// Port returns the configured HTTP port for the Dexus engine.
func (s *Server) Port() int {
	return s.cfg.Server.Port
}

// StartModule starts a single module by name.
func (s *Server) StartModule(name string) error {
	return s.inner.GetManager().StartModule(name)
}

// StopModule stops a single module by name.
func (s *Server) StopModule(name string) error {
	return s.inner.GetManager().StopModule(name)
}

// ListModules returns a snapshot of all configured modules with their state.
func (s *Server) ListModules() []ModuleInfo {
	instances := s.inner.GetManager().ListModules()
	cfgModules := s.cfg.SnapshotModules()
	result := make([]ModuleInfo, 0, len(cfgModules))
	for _, mod := range cfgModules {
		info := ModuleInfo{
			Name:       mod.Name,
			Version:    mod.Version,
			Status:     "stopped",
			Autostart:  mod.Autostart,
			Frontend:   mod.Frontend,
			Console:    cloneConsole(mod.Console),
			Command:    mod.Command,
			Args:       append([]string(nil), mod.CommandArgs...),
			WorkDir:    mod.WorkDir,
			Parameters: mod.Parameters,
		}
		if settings, ok := s.cfg.GetModuleSettings(mod.Name); ok {
			info.Args = append(info.Args, settings.Args...)
		}
		if inst, ok := instances[mod.Name]; ok {
			info.Status = string(inst.Status)
			info.Port = inst.Port
			info.PID = inst.PID
			if !inst.StartTime.IsZero() {
				t := inst.StartTime
				info.StartTime = &t
			}
			info.LastError = inst.LastError
		}
		result = append(result, info)
	}
	return result
}

// ModuleConsoleProcess is an interactive package-owned CLI prepared for
// Bubble Tea (or any equivalent terminal host). Run re-reads current runtime
// state and invokes the same launch validator used for the supervised module
// immediately before creating the console process.
type ModuleConsoleProcess struct {
	server *Server
	name   string
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

// SetStdin, SetStdout and SetStderr make ModuleConsoleProcess compatible with
// terminal hosts that suspend their own screen while a child owns the console.
func (process *ModuleConsoleProcess) SetStdin(value io.Reader)  { process.stdin = value }
func (process *ModuleConsoleProcess) SetStdout(value io.Writer) { process.stdout = value }
func (process *ModuleConsoleProcess) SetStderr(value io.Writer) { process.stderr = value }

// Run executes the package's CLI in the current terminal.
func (process *ModuleConsoleProcess) Run() error {
	command, err := process.server.moduleConsoleCommand(process.name)
	if err != nil {
		return err
	}
	command.Stdin = process.stdin
	command.Stdout = process.stdout
	command.Stderr = process.stderr
	if err := process.server.inner.GetManager().ValidateLaunch(process.name); err != nil {
		return fmt.Errorf("module console launch validation failed: %w", err)
	}
	return command.Run()
}

// ModuleConsole returns an executable terminal handoff for a module that
// explicitly declares a native CLI. Modules without it remain lifecycle-only.
func (s *Server) ModuleConsole(name string) (*ModuleConsoleProcess, error) {
	if _, err := s.moduleConsoleCommand(name); err != nil {
		return nil, err
	}
	return &ModuleConsoleProcess{server: s, name: name}, nil
}

func (s *Server) moduleConsoleCommand(name string) (*exec.Cmd, error) {
	runtimeConfig, ok := s.cfg.ResolveModule(name)
	if !ok {
		return nil, fmt.Errorf("module %q not found", name)
	}
	module := runtimeConfig.Module
	if module.Console == nil || !module.Console.Interactive() {
		return nil, fmt.Errorf("module %q does not provide a CLI interface", name)
	}
	instance, err := s.inner.GetManager().GetModuleStatus(name)
	if err != nil || string(instance.Status) != "running" {
		return nil, fmt.Errorf("module %q must be running before its CLI can be opened", name)
	}
	expand := func(value string) string {
		return strings.NewReplacer(
			"${PORT}", fmt.Sprint(instance.Port),
			"${APP_DIR}", module.WorkDir,
			"${APP_NAME}", module.Name,
		).Replace(value)
	}
	parts := append([]string(nil), module.CommandArgs...)
	if len(parts) == 0 {
		parts = modules.SplitCommand(module.Command, module.WorkDir, expand)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("module %q has no native command for its CLI", name)
	}
	for index := range parts {
		parts[index] = expand(parts[index])
	}
	for _, argument := range module.Console.Args {
		parts = append(parts, expand(argument))
	}
	commandPath, err := modules.ProgramPath(parts[0], module.WorkDir)
	if err != nil {
		return nil, err
	}
	command := exec.Command(commandPath, parts[1:]...)
	command.Dir = module.WorkDir
	command.Env = append(s.inner.GetManager().ConsoleEnvironment(instance.Port, runtimeConfig),
		consolekit.EnvConsole+"=1",
		consolekit.EnvRenderer+"="+module.Console.Renderer,
	)
	return command, nil
}

// AcquireModuleRemovalLease prevents another Dexus instance from starting the
// same alias from the same work tree while an embedding host performs a
// transactional uninstall. The caller must close the returned lease.
func (s *Server) AcquireModuleRemovalLease(name string) (io.Closer, error) {
	return s.inner.GetManager().AcquireModuleRemovalLease(name)
}

// ModuleContainerDataPending checks local Docker history without contacting a
// daemon. A positive or uncertain result prevents falsely reporting that all
// module data was deleted. Call under the removal lease before deleting data.
func (s *Server) ModuleContainerDataPending(name string) (bool, error) {
	return s.inner.GetManager().ModuleContainerDataPending(name)
}

// GetLogs returns the captured log lines for a module (ring buffer, up to 1000 lines).
func (s *Server) GetLogs(name string) []string {
	return s.inner.GetManager().GetLogs(name)
}

// SetModuleAutostart updates the autostart flag for a module and persists it.
func (s *Server) SetModuleAutostart(name string, autostart bool) error {
	return s.cfg.UpdateModuleAutostart(name, autostart)
}

// SetSessionArgs sets process-lifetime launch arguments for one app alias
// (e.g. parsed from the host's command line). They are appended after the
// persisted launch profile on every start of that module and are never
// written to disk. Empty args clear a previously set overlay.
func (s *Server) SetSessionArgs(name string, args []string) error {
	return s.cfg.SetSessionArgs(name, args)
}

// ModuleConfig is the full editable configuration for a module.
type ModuleConfig struct {
	Command       string                 `json:"command"`
	CommandArgs   []string               `json:"command_args,omitempty"`
	RuntimePolicy *ModuleRuntimePolicy   `json:"runtime_policy,omitempty"`
	Args          []string               `json:"args"`
	Env           map[string]string      `json:"env"`
	SecretEnvKeys []string               `json:"secret_env_keys"`
	SecretEnv     map[string]*string     `json:"secret_env,omitempty"`
	WorkDir       string                 `json:"workdir"`
	Version       string                 `json:"version"`
	Autostart     bool                   `json:"autostart"`
	Frontend      bool                   `json:"frontend"`
	Parameters    map[string]interface{} `json:"parameters"`
}

// GetModuleConfig returns the full editable config for a module.
func (s *Server) GetModuleConfig(name string) (*ModuleConfig, error) {
	settings, ok := s.cfg.GetModuleSettings(name)
	if !ok {
		return nil, fmt.Errorf("module %q not found", name)
	}
	mod := settings.Module
	params := mod.Parameters
	if params == nil {
		params = map[string]interface{}{}
	}
	env := settings.Env
	if env == nil {
		env = map[string]string{}
	}
	args := settings.Args
	if args == nil {
		args = []string{}
	}
	return &ModuleConfig{
		Command:       mod.Command,
		CommandArgs:   append([]string(nil), mod.CommandArgs...),
		RuntimePolicy: config.CloneRuntimePolicy(mod.RuntimePolicy),
		Args:          args,
		Env:           env,
		SecretEnvKeys: settings.SecretEnvKeys,
		WorkDir:       mod.WorkDir,
		Version:       mod.Version,
		Autostart:     mod.Autostart,
		Frontend:      mod.Frontend,
		Parameters:    params,
	}, nil
}

// SetModuleConfig updates the full editable config for a module and persists it.
func (s *Server) SetModuleConfig(name string, cfg ModuleConfig) error {
	if cfg.CommandArgs == nil {
		if current, ok := s.cfg.GetModuleSettings(name); ok && current.Module.Command == cfg.Command {
			cfg.CommandArgs = append([]string(nil), current.Module.CommandArgs...)
			if cfg.RuntimePolicy == nil {
				cfg.RuntimePolicy = config.CloneRuntimePolicy(current.Module.RuntimePolicy)
			}
		}
	}
	if cfg.Version == "" {
		if current, ok := s.cfg.GetModuleSettings(name); ok {
			cfg.Version = current.Module.Version
		}
	}
	return s.cfg.UpdateModuleRuntime(name, config.ModuleRuntimeUpdate{
		Command: cfg.Command, CommandArgs: cfg.CommandArgs, RuntimePolicy: cfg.RuntimePolicy, WorkDir: cfg.WorkDir, Version: cfg.Version,
		Autostart: cfg.Autostart, Frontend: cfg.Frontend,
		Parameters: cfg.Parameters, Args: cfg.Args, Env: cfg.Env,
		SecretEnv: cfg.SecretEnv,
	})
}

// SetModuleSecrets changes secret environment variables of a module and leaves
// the rest of its configuration alone. A nil value deletes one.
func (s *Server) SetModuleSecrets(name string, changes map[string]*string) error {
	return s.cfg.UpdateModuleSecrets(name, changes)
}

// RegisterModule adds a new module to the config, persists it, and makes it
// immediately available for start/stop without restarting the engine.
func (s *Server) RegisterModule(name, version, command, workDir string, autostart, frontend bool) error {
	return s.RegisterModuleWithConsole(name, version, command, workDir, autostart, frontend, nil)
}

// RegisterModuleWithConsole registers a package and its optional native CLI.
func (s *Server) RegisterModuleWithConsole(name, version, command, workDir string, autostart, frontend bool, console *consolekit.Declaration) error {
	return s.RegisterModuleWithLaunch(name, version, command, nil, workDir, autostart, frontend, console)
}

// RegisterModuleWithLaunch persists package-owned argv separately from the
// user's optional Args overlay. Legacy scalar commands use the wrapper above.
func (s *Server) RegisterModuleWithLaunch(name, version, command string, commandArgs []string, workDir string, autostart, frontend bool, console *consolekit.Declaration) error {
	return s.RegisterModuleWithRuntimePolicy(name, version, command, commandArgs, workDir, autostart, frontend, console, nil)
}

type ModuleRuntimePolicy = config.RuntimePolicy

func (s *Server) RegisterModuleWithRuntimePolicy(name, version, command string, commandArgs []string, workDir string, autostart, frontend bool, console *consolekit.Declaration, policy *ModuleRuntimePolicy) error {
	if err := policy.Validate(); err != nil {
		return err
	}
	if len(commandArgs) > 0 && commandArgs[0] != command {
		return fmt.Errorf("structured command differs from argv executable")
	}
	if console != nil {
		if err := console.Validate(); err != nil {
			return fmt.Errorf("invalid module console: %w", err)
		}
	}
	return s.cfg.AddModule(config.Module{
		Name:          name,
		Version:       version,
		Command:       command,
		CommandArgs:   append([]string(nil), commandArgs...),
		RuntimePolicy: config.CloneRuntimePolicy(policy),
		WorkDir:       workDir,
		Autostart:     autostart,
		Frontend:      frontend,
		Console:       cloneConsole(console),
	})
}

// SetModuleConsole updates the package-owned CLI capability. Passing nil
// explicitly removes a stale capability during a package upgrade.
func (s *Server) SetModuleConsole(name string, console *consolekit.Declaration) error {
	return s.cfg.UpdateModuleConsole(name, console)
}

func cloneConsole(value *consolekit.Declaration) *consolekit.Declaration {
	if value == nil {
		return nil
	}
	copy := *value
	copy.Args = append([]string(nil), value.Args...)
	return &copy
}

// UnregisterModule removes a module from the config and persists it.
// The module must be stopped first.
func (s *Server) UnregisterModule(name string) error {
	module, _ := s.cfg.ResolveModule(name)
	if err := s.cfg.RemoveModule(name); err != nil {
		return err
	}
	s.inner.GetManager().DropContainerImage(module.Module)
	return nil
}

// RunningCount returns the number of currently running modules.
func (s *Server) RunningCount() int {
	count := 0
	for _, m := range s.inner.GetManager().ListModules() {
		if m.Status == modules.StatusRunning {
			count++
		}
	}
	return count
}
