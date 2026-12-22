// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

// Package config loads, migrates and persists the dexus.yml configuration.
package config

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/quardexus/dexus/consolekit"
	"gopkg.in/yaml.v3"
)

// Module describes the static configuration for a single module.
type Module struct {
	Name          string                  `yaml:"name"`
	Version       string                  `yaml:"version,omitempty"`
	Command       string                  `yaml:"command"`
	WorkDir       string                  `yaml:"workdir,omitempty"`
	Autostart     bool                    `yaml:"autostart"`
	Frontend      bool                    `yaml:"frontend,omitempty"`
	Console       *consolekit.Declaration `yaml:"console,omitempty"`
	RuntimePolicy *RuntimePolicy          `yaml:"runtime_policy,omitempty"`
	Parameters    map[string]interface{}  `yaml:"parameters,omitempty"`

	// CommandArgs holds the raw argv elements when command is given as a YAML
	// sequence, so paths containing spaces survive without word-splitting at
	// launch. Derived from the command node on load; not serialized.
	CommandArgs []string `yaml:"-"`
}

// UnmarshalYAML implements custom parsing for Module to support
// command defined either as a string or as a sequence of strings.
func (m *Module) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("module must be a mapping node")
	}

	// Extract fields except command via an auxiliary struct to avoid type conflicts
	var aux struct {
		Name          string                  `yaml:"name"`
		Version       string                  `yaml:"version,omitempty"`
		WorkDir       string                  `yaml:"workdir,omitempty"`
		Autostart     bool                    `yaml:"autostart"`
		Frontend      bool                    `yaml:"frontend,omitempty"`
		Console       *consolekit.Declaration `yaml:"console,omitempty"`
		RuntimePolicy *RuntimePolicy          `yaml:"runtime_policy,omitempty"`
		Parameters    map[string]interface{}  `yaml:"parameters,omitempty"`
	}
	if err := value.Decode(&aux); err != nil {
		return err
	}
	if aux.Console != nil {
		if err := aux.Console.Validate(); err != nil {
			return fmt.Errorf("invalid module console: %w", err)
		}
	}
	if err := aux.RuntimePolicy.Validate(); err != nil {
		return err
	}

	// Manually parse the command field supporting string or sequence
	var command string
	var commandArgs []string
	for i := 0; i+1 < len(value.Content); i += 2 {
		key := value.Content[i]
		val := value.Content[i+1]
		if key.Value == "command" {
			switch val.Kind {
			case yaml.ScalarNode:
				command = val.Value
			case yaml.SequenceNode:
				parts := make([]string, 0, len(val.Content))
				for i, n := range val.Content {
					if n.Kind == yaml.ScalarNode {
						parts = append(parts, n.Value)
					} else {
						// An alias resolves to its text; anything else is no argument.
						var rendered string
						if err := n.Decode(&rendered); err != nil {
							return fmt.Errorf("command entry %d of module %q is not text (line %d)", i+1, aux.Name, n.Line)
						}
						parts = append(parts, rendered)
					}
				}
				commandArgs = parts
				if len(parts) > 0 {
					command = parts[0]
				}
			default:
				return fmt.Errorf("unsupported YAML kind for command: %v", val.Kind)
			}
			break
		}
	}

	m.Name = aux.Name
	m.Version = aux.Version
	m.WorkDir = aux.WorkDir
	m.Autostart = aux.Autostart
	m.Frontend = aux.Frontend
	m.Console = cloneConsoleDeclaration(aux.Console)
	m.RuntimePolicy = CloneRuntimePolicy(aux.RuntimePolicy)
	m.Parameters = aux.Parameters
	m.Command = command
	m.CommandArgs = commandArgs
	return nil
}

// ServerConfig holds the configuration for the main Dexus server.
type ServerConfig struct {
	Host              string    `yaml:"host,omitempty"`
	Port              int       `yaml:"port"`
	P2PDataDir        string    `yaml:"p2p_data_dir,omitempty"`
	ModuleLeaseDir    string    `yaml:"module_lease_dir,omitempty"`
	InternalStart     int       `yaml:"internal_start,omitempty"`
	InternalEnd       int       `yaml:"internal_end,omitempty"`
	InternalPortRange PortRange `yaml:"internal_port_range,omitempty"`
	AdminToken        string    `yaml:"-"`
}

func (s ServerConfig) ListenAddress() string {
	host := s.Host
	if host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(s.Port))
}

func (s ServerConfig) ValidateExposure() error {
	// An unset token intentionally keeps the gateway open, including when an
	// operator explicitly binds it beyond loopback. DEXUS_ADMIN_TOKEN remains
	// an opt-in lock rather than a prerequisite for changing the bind address.
	//
	// It stays open, but it does not stay quiet: an unauthenticated control
	// plane reachable from the network is the one combination nobody chooses on
	// purpose, and the earlier silence is what made it a finding rather than a
	// setting. The warning names the fix instead of refusing to start.
	if !s.IsLoopback() && strings.TrimSpace(s.AdminToken) == "" {
		log.Printf("[WARNING] The Dexus control plane is listening on %s with no %s: anyone who can reach this address can start, stop and reconfigure modules. Set the variable to lock it.",
			s.ListenAddress(), AdminTokenEnv)
	}
	return nil
}

func (s ServerConfig) IsLoopback() bool {
	host := strings.Trim(s.Host, "[]")
	if host == "" {
		host = "127.0.0.1"
	}
	loopback := strings.EqualFold(host, "localhost")
	if ip := net.ParseIP(host); ip != nil {
		loopback = ip.IsLoopback()
	}
	return loopback
}

// Config is the top-level configuration structure.
//
// mu guards concurrent access to Modules: writers (AddModule, RemoveModule,
// UpdateModule*) take the write lock for the find+mutate+persist sequence,
// while readers (FindModule, SnapshotModules) take the read lock. The field is
// unexported so yaml (un)marshalling ignores it.
type Config struct {
	Server         ServerConfig                 `yaml:"server"`
	Modules        []Module                     `yaml:"modules"`
	LaunchProfiles map[string]LaunchProfile     `yaml:"launch_profiles,omitempty"`
	mu             sync.RWMutex                 `yaml:"-"`
	sourcePath     string                       `yaml:"-"`
	secretsPath    string                       `yaml:"-"`
	moduleSecrets  map[string]map[string]string `yaml:"-"`
	// storedAdminToken preserves a token written by versions that generated one
	// automatically. It is no longer applied unless the operator explicitly sets
	// DEXUS_ADMIN_TOKEN, but retaining it avoids rewriting unrelated secrets.
	storedAdminToken string `yaml:"-"`
	// sessionArgs holds per-alias launch arguments supplied for this process
	// lifetime only (e.g. from the host's own command line). They are appended
	// after the persisted launch profile at resolve time and are never saved.
	sessionArgs map[string][]string `yaml:"-"`
	// Values from the environment and what they replaced, which a save writes back.
	hostFromEnv, savedHost string `yaml:"-"`
	portFromEnv, savedPort int    `yaml:"-"`
}

const DefaultConfigFile = "dexus.yml"

// AdminTokenEnv enables the optional gateway control-plane token.
const AdminTokenEnv = "DEXUS_ADMIN_TOKEN"

// InheritedEnvironment is the engine's own environment without its admin token and the hidden names.
func InheritedEnvironment(hidden ...string) []string {
	hidden = append([]string{AdminTokenEnv}, hidden...)
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.ContainsFunc(hidden, func(other string) bool {
			return name == other || runtime.GOOS == "windows" && strings.EqualFold(name, other)
		})
	})
}

// PortRange represents a start/end range for internal ports.
type PortRange struct {
	Start int `yaml:"start"`
	End   int `yaml:"end"`
}

// LoadFromFile reads the configuration from a specific file.
func LoadFromFile(filename string) (*Config, error) {
	if _, err := os.Stat(filename); os.IsNotExist(err) {
		dir := filepath.Dir(filename)
		if err := ensureDurableDirectory(dir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create config directory: %w", err)
		}
		cfg := createDefaultConfig()
		cfg.sourcePath = filename
		if err := cfg.initializeRuntimeState(filename); err != nil {
			return nil, err
		}
		if err := cfg.SaveToFile(filename); err != nil {
			return nil, fmt.Errorf("failed to create default config: %w", err)
		}
		return cfg, nil
	}

	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file '%s': %w", filename, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config file '%s': %w", filename, err)
	}
	cfg.sourcePath = filename
	if err := cfg.initializeRuntimeState(filename); err != nil {
		return nil, err
	}

	// Migration: support new format server.internal_port_range {start,end}
	// If provided, copy values into InternalStart/End for runtime usage
	if cfg.Server.InternalPortRange.Start != 0 || cfg.Server.InternalPortRange.End != 0 {
		cfg.Server.InternalStart = cfg.Server.InternalPortRange.Start
		cfg.Server.InternalEnd = cfg.Server.InternalPortRange.End
	}

	applyEnvironmentOverrides(&cfg)
	if cfg.Server.Host == "" {
		cfg.Server.Host = "127.0.0.1"
	}
	return &cfg, nil
}

// SaveToFile writes the current configuration back to a file.
//
// It does NOT take c.mu itself: writer methods call it while already holding
// the write lock, and locking again would deadlock. Callers that mutate
// Modules concurrently must hold c.mu.
func (c *Config) SaveToFile(filename string) error {
	// Prepare a write copy that prefers the new internal_port_range format.
	// Build it field-by-field (rather than wc := *c) so the embedded mutex is
	// not copied, which would trip go vet copylocks.
	wc := Config{
		Server:         c.Server,
		Modules:        c.Modules,
		LaunchProfiles: c.LaunchProfiles,
	}
	// Ensure new format reflects runtime values
	wc.Server.InternalPortRange = PortRange{Start: c.Server.InternalStart, End: c.Server.InternalEnd}
	// Zero legacy fields so they are omitted by yaml (omitempty)
	wc.Server.InternalStart = 0
	wc.Server.InternalEnd = 0
	// A value that differs from the environment's was changed since the load.
	if c.hostFromEnv != "" && c.Server.Host == c.hostFromEnv {
		wc.Server.Host = c.savedHost
	}
	if c.portFromEnv != 0 && c.Server.Port == c.portFromEnv {
		wc.Server.Port = c.savedPort
	}

	data, err := yaml.Marshal(&wc)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	if err := atomicWriteFileWithOptions(filename, data, 0o600, atomicWriteOptions{AllowCreate: true}); err != nil {
		return fmt.Errorf("atomically persist config: %w", err)
	}
	return nil
}

// FindModule retrieves a module's configuration by its name.
//
// It returns a pointer into the underlying slice; callers must not mutate the
// returned Module concurrently with the writer methods. Use it for reads.
func (c *Config) FindModule(name string) *Module {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.findModuleLocked(name)
}

// findModuleLocked finds a module without locking. Callers must hold c.mu
// (read or write) for the duration they use the returned pointer.
func (c *Config) findModuleLocked(name string) *Module {
	for i := range c.Modules {
		if c.Modules[i].Name == name {
			return &c.Modules[i]
		}
	}
	return nil
}

// SnapshotModules returns a copy of the configured modules under the read lock,
// safe to iterate while writers may be mutating the config concurrently.
func (c *Config) SnapshotModules() []Module {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]Module, len(c.Modules))
	for i := range c.Modules {
		out[i] = cloneModule(c.Modules[i])
	}
	return out
}

// ModuleCount returns the number of configured modules under the read lock.
func (c *Config) ModuleCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.Modules)
}

func (c *Config) persistencePath() string {
	if c.sourcePath != "" {
		return c.sourcePath
	}
	return DefaultConfigFile
}

// AddModule appends a module to the config and persists it.
// Returns an error if a module with that name already exists.
func (c *Config) AddModule(mod Module) error {
	if err := mod.RuntimePolicy.Validate(); err != nil {
		return err
	}
	if len(mod.CommandArgs) > 0 {
		if mod.CommandArgs[0] != mod.Command {
			return fmt.Errorf("structured command differs from argv executable")
		}
		if err := validateRuntimeCollections(mod.CommandArgs, nil, nil); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureRuntimeStateLocked()
	if c.findModuleLocked(mod.Name) != nil {
		return fmt.Errorf("module %q already registered", mod.Name)
	}
	mod = cloneModule(mod)
	previousLen := len(c.Modules)
	c.Modules = append(c.Modules, mod)
	if err := c.SaveToFile(c.persistencePath()); err != nil {
		if !writeWasCommitted(err) {
			c.Modules = c.Modules[:previousLen]
		}
		return err
	}
	return nil
}

// RemoveModule removes a module from the config and persists it.
func (c *Config) RemoveModule(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureRuntimeStateLocked()
	idx := -1
	for i, m := range c.Modules {
		if m.Name == name {
			idx = i
			break
		}
	}
	if idx == -1 {
		return fmt.Errorf("module %q not found", name)
	}
	// On an error the module may be back, and then it keeps its arguments.
	defer func() {
		if c.findModuleLocked(name) == nil {
			delete(c.sessionArgs, name)
		}
	}()
	oldModule := cloneModule(c.Modules[idx])
	oldProfile, hadProfile := c.LaunchProfiles[name]
	oldProfile = cloneLaunchProfile(oldProfile)
	oldSecrets, hadSecrets := c.moduleSecrets[name]
	oldSecrets = cloneStringMap(oldSecrets)
	c.Modules = append(c.Modules[:idx], c.Modules[idx+1:]...)
	delete(c.LaunchProfiles, name)
	delete(c.moduleSecrets, name)
	if err := c.SaveToFile(c.persistencePath()); err != nil {
		if !writeWasCommitted(err) {
			c.Modules = append(c.Modules, Module{})
			copy(c.Modules[idx+1:], c.Modules[idx:])
			c.Modules[idx] = oldModule
			restoreProfile(c.LaunchProfiles, name, oldProfile, hadProfile)
			restoreStringMap(c.moduleSecrets, name, oldSecrets, hadSecrets)
			return err
		}
		if hadSecrets {
			if secretErr := c.saveSecrets(); secretErr != nil {
				if !writeWasCommitted(secretErr) {
					restoreStringMap(c.moduleSecrets, name, oldSecrets, hadSecrets)
				}
				return errors.Join(err, fmt.Errorf("persist app secrets after committed config replacement: %w", secretErr))
			}
		}
		return err
	}
	if hadSecrets {
		if err := c.saveSecrets(); err != nil {
			if writeWasCommitted(err) {
				return err
			}
			removedModules := append([]Module(nil), c.Modules...)
			removedProfiles := make(map[string]LaunchProfile, len(c.LaunchProfiles))
			for alias, profile := range c.LaunchProfiles {
				removedProfiles[alias] = cloneLaunchProfile(profile)
			}
			c.Modules = append(c.Modules, Module{})
			copy(c.Modules[idx+1:], c.Modules[idx:])
			c.Modules[idx] = oldModule
			restoreProfile(c.LaunchProfiles, name, oldProfile, hadProfile)
			restoreStringMap(c.moduleSecrets, name, oldSecrets, hadSecrets)
			if restoreErr := c.SaveToFile(c.persistencePath()); restoreErr != nil {
				if writeWasCommitted(restoreErr) {
					return errors.Join(err, fmt.Errorf("restore config durability after app secrets failure: %w", restoreErr))
				}
				c.Modules = removedModules
				c.LaunchProfiles = removedProfiles
				return errors.Join(err, fmt.Errorf("restore config after app secrets failure: %w", restoreErr))
			}
			return err
		}
	}
	return nil
}

// UpdateModuleParameters replaces the parameters map for a module and saves it.
func (c *Config) UpdateModuleParameters(name string, params map[string]interface{}) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	module := c.findModuleLocked(name)
	if module == nil {
		return fmt.Errorf("module %s not found", name)
	}
	previous := cloneInterfaceMap(module.Parameters)
	module.Parameters = cloneInterfaceMap(params)
	if err := c.SaveToFile(c.persistencePath()); err != nil {
		if !writeWasCommitted(err) {
			module.Parameters = previous
		}
		return err
	}
	return nil
}

// UpdateModuleConfig updates all editable fields of a module and saves.
func (c *Config) UpdateModuleConfig(name, command, workDir, version string, autostart, frontend bool, params map[string]interface{}) error {
	return c.UpdateModuleRuntime(name, ModuleRuntimeUpdate{
		Command: command, WorkDir: workDir, Version: version,
		Autostart: autostart, Frontend: frontend, Parameters: params,
	})
}

// UpdateModuleAutostart changes the autostart flag for a module and saves it.
func (c *Config) UpdateModuleAutostart(name string, autostart bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	module := c.findModuleLocked(name)
	if module == nil {
		return fmt.Errorf("module %s not found", name)
	}

	previous := module.Autostart
	module.Autostart = autostart
	if err := c.SaveToFile(c.persistencePath()); err != nil {
		if !writeWasCommitted(err) {
			module.Autostart = previous
		}
		return err
	}
	return nil
}

// UpdateModuleConsole replaces the package-owned optional terminal contract.
// A nil declaration removes interactive CLI support from the module.
func (c *Config) UpdateModuleConsole(name string, declaration *consolekit.Declaration) error {
	if declaration != nil {
		if err := declaration.Validate(); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	module := c.findModuleLocked(name)
	if module == nil {
		return fmt.Errorf("module %s not found", name)
	}
	previous := cloneConsoleDeclaration(module.Console)
	module.Console = cloneConsoleDeclaration(declaration)
	if err := c.SaveToFile(c.persistencePath()); err != nil {
		if !writeWasCommitted(err) {
			module.Console = previous
		}
		return err
	}
	return nil
}

// createDefaultConfig generates a configuration with example modules.
func createDefaultConfig() *Config {
	cfg := &Config{
		Server: ServerConfig{
			Host:          "127.0.0.1",
			Port:          33787,
			InternalStart: 34000,
			InternalEnd:   34999,
		},
		Modules:        []Module{},
		LaunchProfiles: map[string]LaunchProfile{},
		sourcePath:     DefaultConfigFile,
		secretsPath:    secretsPathForConfig(DefaultConfigFile),
		moduleSecrets:  map[string]map[string]string{},
	}
	applyEnvironmentOverrides(cfg)
	return cfg
}

// applyEnvironmentOverrides allows setting server port via environment variables.
func applyEnvironmentOverrides(cfg *Config) {
	if host := os.Getenv("DEXUS_HOST"); host != "" {
		cfg.hostFromEnv, cfg.savedHost = host, cfg.Server.Host
		cfg.Server.Host = host
	}
	if port := getEnvAsInt("DEXUS_PORT", 0); port != 0 {
		cfg.portFromEnv, cfg.savedPort = port, cfg.Server.Port
		cfg.Server.Port = port
	}
	// Assign only when set: an unconditional assignment would discard the token
	// loaded from the secrets file.
	if token := strings.TrimSpace(os.Getenv(AdminTokenEnv)); token != "" {
		cfg.Server.AdminToken = token
	}
}

// getEnvAsInt is a helper to read an environment variable as an integer.
func getEnvAsInt(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
	}
	return defaultValue
}
