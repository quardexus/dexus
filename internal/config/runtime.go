// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/quardexus/dexus/consolekit"
)

const secretStoreVersion = 1

var environmentKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type committedWriteError struct{ err error }

func (e *committedWriteError) Error() string { return e.err.Error() }
func (e *committedWriteError) Unwrap() error { return e.err }

func writeWasCommitted(err error) bool {
	var committed *committedWriteError
	return errors.As(err, &committed)
}

var syncDirectoryAfterReplace = syncDirectory
var replaceFileForAtomicWrite = replaceFileDurable
var atomicWriteLstat = os.Lstat
var atomicWriteRemove = os.Remove
var atomicWriteStat = func(file *os.File) (os.FileInfo, error) { return file.Stat() }

type atomicWriteOptions struct {
	AllowCreate bool
	Secret      bool
}

// LaunchProfile contains host-owned process settings for one app alias. It is
// deliberately separate from Module so package updates cannot overwrite it.
type LaunchProfile struct {
	Args []string          `yaml:"args,omitempty"`
	Env  map[string]string `yaml:"env,omitempty"`
}

// ModuleRuntime is the fully resolved launch configuration for one app. Env
// includes write-only secret values and must never be returned by an API.
type ModuleRuntime struct {
	Module Module
	Args   []string
	Env    map[string]string
}

// ModuleSettings is the safe editable view of one app. Only secret names are
// exposed; their values remain write-only.
type ModuleSettings struct {
	Module        Module
	Args          []string
	Env           map[string]string
	SecretEnvKeys []string
}

// ModuleRuntimeUpdate contains the complete module fields plus optional
// host-owned launch-profile updates. Nil Args, Env, or SecretEnv preserve the
// corresponding profile collection. A nil secret value deletes that key.
type ModuleRuntimeUpdate struct {
	Command string
	// CommandArgs is an explicit complete argv, including executable. Nonempty
	// values are persisted as a YAML sequence and never reparsed as a command.
	CommandArgs   []string
	RuntimePolicy *RuntimePolicy
	WorkDir       string
	Version       string
	Autostart     bool
	Frontend      bool
	Parameters    map[string]interface{}
	Args          []string
	Env           map[string]string
	SecretEnv     map[string]*string
}

type secretStore struct {
	Version int `json:"version"`
	// AdminToken is retained for compatibility with versions that generated a
	// gateway token automatically. Current versions do not apply it implicitly.
	AdminToken string                       `json:"admin_token,omitempty"`
	Apps       map[string]map[string]string `json:"apps"`
}

func secretsPathForConfig(filename string) string {
	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	if base == "" {
		base = filename
	}
	return base + ".secrets.json"
}

func (c *Config) initializeRuntimeState(filename string) error {
	if c.LaunchProfiles == nil {
		c.LaunchProfiles = map[string]LaunchProfile{}
	}
	c.secretsPath = secretsPathForConfig(filename)
	c.moduleSecrets = map[string]map[string]string{}
	if err := c.loadSecrets(); err != nil {
		return err
	}
	for alias, profile := range c.LaunchProfiles {
		if strings.TrimSpace(alias) == "" {
			return fmt.Errorf("launch profile alias cannot be empty")
		}
		if err := validateRuntimeCollections(profile.Args, profile.Env, c.moduleSecrets[alias]); err != nil {
			return fmt.Errorf("invalid launch profile %q: %w", alias, err)
		}
	}
	for alias, secrets := range c.moduleSecrets {
		if _, ok := c.LaunchProfiles[alias]; ok {
			continue
		}
		if err := validateRuntimeCollections(nil, nil, secrets); err != nil {
			return fmt.Errorf("invalid secret profile %q: %w", alias, err)
		}
	}
	return nil
}

func (c *Config) ensureRuntimeStateLocked() {
	if c.LaunchProfiles == nil {
		c.LaunchProfiles = map[string]LaunchProfile{}
	}
	if c.moduleSecrets == nil {
		c.moduleSecrets = map[string]map[string]string{}
	}
	if c.secretsPath == "" {
		c.secretsPath = secretsPathForConfig(c.persistencePath())
	}
}

func (c *Config) loadSecrets() error {
	data, err := os.ReadFile(c.secretsPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read app secrets: %w", err)
	}
	var store secretStore
	if err := json.Unmarshal(data, &store); err != nil {
		return fmt.Errorf("parse app secrets: %w", err)
	}
	if store.Version != secretStoreVersion {
		return fmt.Errorf("unsupported app secrets version %d", store.Version)
	}
	if store.Apps != nil {
		c.moduleSecrets = store.Apps
	}
	c.storedAdminToken = strings.TrimSpace(store.AdminToken)
	return nil
}

// saveSecrets persists the write-only store. The caller must hold c.mu.
func (c *Config) saveSecrets() error {
	c.ensureRuntimeStateLocked()
	store := secretStore{Version: secretStoreVersion, AdminToken: c.storedAdminToken, Apps: c.moduleSecrets}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal app secrets: %w", err)
	}
	data = append(data, '\n')
	if err := atomicWriteFileWithOptions(c.secretsPath, data, 0o600, atomicWriteOptions{AllowCreate: true, Secret: true}); err != nil {
		return fmt.Errorf("write app secrets: %w", err)
	}
	return nil
}

func atomicWriteFile(filename string, data []byte, mode os.FileMode) error {
	return atomicWriteFileWithOptions(filename, data, mode, atomicWriteOptions{AllowCreate: true})
}

func atomicWriteFileWithOptions(filename string, data []byte, mode os.FileMode, options atomicWriteOptions) (resultErr error) {
	dir := filepath.Dir(filename)
	parent, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !parent.IsDir() || parent.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("persistence parent is not a real directory")
	}

	target, targetErr := atomicWriteLstat(filename)
	targetExists := targetErr == nil
	switch {
	case targetExists && (!target.Mode().IsRegular() || target.Mode()&os.ModeSymlink != 0):
		return fmt.Errorf("persistence target is not a real regular file")
	case targetExists:
		mode = target.Mode().Perm()
	case errors.Is(targetErr, os.ErrNotExist) && options.AllowCreate:
	case targetErr != nil:
		return targetErr
	default:
		return os.ErrNotExist
	}
	if options.Secret {
		mode = 0o600
	}
	if targetExists {
		linked, err := fileHasMultipleLinks(filename, target)
		if err != nil {
			return err
		}
		if linked {
			return fmt.Errorf("persistence target has multiple hard links")
		}
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(filename)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	var tmpInfo os.FileInfo
	replaced := false
	defer func() {
		if replaced {
			return
		}
		if removeErr := atomicWriteRemove(tmpName); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			var truncateErr error
			if options.Secret && tmpInfo != nil {
				truncateErr = truncateAtomicSecretTemp(tmpName, tmpInfo)
			}
			cleanupErr := fmt.Errorf("remove atomic-write temporary file: %w", removeErr)
			resultErr = errors.Join(resultErr, cleanupErr, truncateErr)
		}
	}()
	tmpInfo, err = atomicWriteStat(tmp)
	if err != nil {
		return errors.Join(err, tmp.Close())
	}
	if targetExists {
		if err := copyReplacementMetadata(filename, target, tmp); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if options.Secret {
		if err := restrictSecretMetadata(tmpName); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("restrict secret temporary metadata: %w", err)
		}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := replaceFileForAtomicWrite(tmpName, filename); err != nil {
		return err
	}
	replaced = true
	if err := syncDirectoryAfterReplace(dir); err != nil {
		return &committedWriteError{err: fmt.Errorf("sync persistence directory after committed replacement: %w", err)}
	}
	return nil
}

func truncateAtomicSecretTemp(path string, expected os.FileInfo) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open secret temporary for cleanup: %w", err)
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect secret temporary for cleanup: %w", err)
	}
	if !current.Mode().IsRegular() || !os.SameFile(expected, current) {
		return fmt.Errorf("secret temporary changed before cleanup")
	}
	if err := file.Truncate(0); err != nil {
		return fmt.Errorf("truncate secret temporary after cleanup failure: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync truncated secret temporary: %w", err)
	}
	return nil
}

func ensureDurableDirectory(path string, mode os.FileMode) error {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("persistence parent is not a real directory")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return err
	}
	if err := ensureDurableDirectory(parent, mode); err != nil {
		return err
	}
	if err := os.Mkdir(path, mode); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("persistence parent appeared as a non-directory")
		}
	}
	if err := syncDirectory(path); err != nil {
		return err
	}
	return syncDirectory(parent)
}

// GetModuleSettings returns a detached, secret-safe view of one alias.
func (c *Config) GetModuleSettings(name string) (ModuleSettings, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	module := c.findModuleLocked(name)
	if module == nil {
		return ModuleSettings{}, false
	}
	profile := c.LaunchProfiles[name]
	keys := make([]string, 0, len(c.moduleSecrets[name]))
	for key := range c.moduleSecrets[name] {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return ModuleSettings{
		Module:        cloneModule(*module),
		Args:          append([]string(nil), profile.Args...),
		Env:           cloneStringMap(profile.Env),
		SecretEnvKeys: keys,
	}, true
}

// ResolveModule returns a detached runtime view. Secret environment values are
// merged only here, immediately before process launch.
func (c *Config) ResolveModule(name string) (ModuleRuntime, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	module := c.findModuleLocked(name)
	if module == nil {
		return ModuleRuntime{}, false
	}
	profile := c.LaunchProfiles[name]
	env := cloneStringMap(profile.Env)
	if env == nil {
		env = map[string]string{}
	}
	for key, value := range c.moduleSecrets[name] {
		env[key] = value
	}
	// Session args go after the profile so that, with standard flag parsers
	// where the last occurrence wins, a value from the host command line
	// overrides the same flag saved in the launch profile.
	args := append([]string(nil), profile.Args...)
	args = append(args, c.sessionArgs[name]...)
	return ModuleRuntime{
		Module: cloneModule(*module),
		Args:   args,
		Env:    env,
	}, true
}

// SetSessionArgs replaces the process-lifetime launch arguments for one app
// alias. They are appended after the persisted launch profile on every module
// start and are never written to disk. Empty args clear the overlay.
func (c *Config) SetSessionArgs(name string, args []string) error {
	if err := validateRuntimeCollections(args, nil, nil); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sessionArgs == nil {
		c.sessionArgs = map[string][]string{}
	}
	if len(args) == 0 {
		delete(c.sessionArgs, name)
		return nil
	}
	c.sessionArgs[name] = append([]string(nil), args...)
	return nil
}

// UpdateModuleRuntime atomically updates package fields and the host-owned
// profile for exactly one app alias.
func (c *Config) UpdateModuleRuntime(name string, update ModuleRuntimeUpdate) error {
	if err := update.RuntimePolicy.Validate(); err != nil {
		return err
	}
	if len(update.CommandArgs) > 0 {
		if update.CommandArgs[0] == "" || update.Command != update.CommandArgs[0] {
			return fmt.Errorf("structured command must name its exact argv executable")
		}
		if err := validateRuntimeCollections(update.CommandArgs, nil, nil); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureRuntimeStateLocked()
	module := c.findModuleLocked(name)
	if module == nil {
		return fmt.Errorf("module %s not found", name)
	}

	oldModule := cloneModule(*module)
	oldProfile, hadProfile := c.LaunchProfiles[name]
	oldProfile = cloneLaunchProfile(oldProfile)
	oldSecrets, hadSecrets := c.moduleSecrets[name]
	oldSecrets = cloneStringMap(oldSecrets)

	profile := cloneLaunchProfile(oldProfile)
	if update.Args != nil {
		profile.Args = append([]string(nil), update.Args...)
	}
	if update.Env != nil {
		profile.Env = cloneStringMap(update.Env)
	}
	secrets := cloneStringMap(oldSecrets)
	if secrets == nil {
		secrets = map[string]string{}
	}
	if update.SecretEnv != nil {
		for key, value := range update.SecretEnv {
			if value == nil {
				delete(secrets, key)
				continue
			}
			secrets[key] = *value
		}
	}
	if err := validateRuntimeCollections(profile.Args, profile.Env, secrets); err != nil {
		return err
	}

	module.Command = update.Command
	module.CommandArgs = append([]string(nil), update.CommandArgs...)
	module.RuntimePolicy = CloneRuntimePolicy(update.RuntimePolicy)
	module.WorkDir = update.WorkDir
	module.Version = update.Version
	module.Autostart = update.Autostart
	module.Frontend = update.Frontend
	module.Parameters = cloneInterfaceMap(update.Parameters)
	if len(profile.Args) == 0 && len(profile.Env) == 0 {
		delete(c.LaunchProfiles, name)
	} else {
		c.LaunchProfiles[name] = profile
	}
	if update.SecretEnv != nil {
		if len(secrets) == 0 {
			delete(c.moduleSecrets, name)
		} else {
			c.moduleSecrets[name] = secrets
		}
	}
	newModule := cloneModule(*module)
	newProfile, hasProfile := c.LaunchProfiles[name]
	newProfile = cloneLaunchProfile(newProfile)
	return c.saveChangeLocked(update.SecretEnv != nil, configChange{
		redo: func() {
			*module = newModule
			restoreProfile(c.LaunchProfiles, name, newProfile, hasProfile)
		},
		undo: func() {
			*module = oldModule
			restoreProfile(c.LaunchProfiles, name, oldProfile, hadProfile)
		},
		undoSecrets: func() { restoreStringMap(c.moduleSecrets, name, oldSecrets, hadSecrets) },
	})
}

// configChange moves one change in memory back and forth. Secrets are separate:
// they have a file of their own.
type configChange struct {
	redo, undo, undoSecrets func()
}

// saveChangeLocked writes a change that is already made in memory, the secrets
// after the configuration. Memory always ends up as the files are, also when
// one of the writes fails.
func (c *Config) saveChangeLocked(secretsChanged bool, change configChange) error {
	configErr := c.SaveToFile(c.persistencePath())
	if configErr != nil && !writeWasCommitted(configErr) {
		change.undo()
		change.undoSecrets()
		return configErr
	}
	if !secretsChanged {
		return configErr
	}
	err := c.saveSecrets()
	if err == nil {
		return configErr
	}
	if configErr != nil {
		if !writeWasCommitted(err) {
			change.undoSecrets()
		}
		return errors.Join(configErr, fmt.Errorf("persist app secrets after committed config replacement: %w", err))
	}
	if writeWasCommitted(err) {
		return err
	}
	change.undo()
	change.undoSecrets()
	if restoreErr := c.SaveToFile(c.persistencePath()); restoreErr != nil {
		if writeWasCommitted(restoreErr) {
			return errors.Join(err, fmt.Errorf("restore config durability after app secrets failure: %w", restoreErr))
		}
		change.redo()
		return errors.Join(err, fmt.Errorf("restore config after app secrets failure: %w", restoreErr))
	}
	return err
}

func validateRuntimeCollections(args []string, env, secrets map[string]string) error {
	if len(args) > 256 {
		return fmt.Errorf("too many launch arguments (maximum 256)")
	}
	for i, arg := range args {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("launch argument %d contains a NUL byte", i+1)
		}
		if len(arg) > 32768 {
			return fmt.Errorf("launch argument %d is too long", i+1)
		}
	}
	seen := map[string]string{}
	for _, collection := range []struct {
		name   string
		values map[string]string
	}{{"environment", env}, {"secret environment", secrets}} {
		if len(collection.values) > 256 {
			return fmt.Errorf("too many %s variables (maximum 256)", collection.name)
		}
		for key, value := range collection.values {
			if !environmentKeyPattern.MatchString(key) {
				return fmt.Errorf("invalid %s variable name %q", collection.name, key)
			}
			canonical := strings.ToUpper(key)
			if canonical == "PORT" {
				return fmt.Errorf("PORT is managed by Dexus and cannot be overridden")
			}
			if previous, exists := seen[canonical]; exists {
				return fmt.Errorf("environment variable %q is duplicated by %q", key, previous)
			}
			seen[canonical] = key
			if strings.ContainsRune(value, 0) {
				return fmt.Errorf("%s variable %q contains a NUL byte", collection.name, key)
			}
		}
	}
	return nil
}

func cloneModule(module Module) Module {
	module.CommandArgs = append([]string(nil), module.CommandArgs...)
	module.RuntimePolicy = CloneRuntimePolicy(module.RuntimePolicy)
	module.Console = cloneConsoleDeclaration(module.Console)
	module.Parameters = cloneInterfaceMap(module.Parameters)
	return module
}

func cloneConsoleDeclaration(value *consolekit.Declaration) *consolekit.Declaration {
	if value == nil {
		return nil
	}
	copy := *value
	copy.Args = append([]string(nil), value.Args...)
	return &copy
}

func cloneLaunchProfile(profile LaunchProfile) LaunchProfile {
	return LaunchProfile{
		Args: append([]string(nil), profile.Args...),
		Env:  cloneStringMap(profile.Env),
	}
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		result[key] = value
	}
	return result
}

func cloneInterfaceMap(values map[string]interface{}) map[string]interface{} {
	if values == nil {
		return nil
	}
	result := make(map[string]interface{}, len(values))
	for key, value := range values {
		result[key] = cloneInterfaceValue(value)
	}
	return result
}

func cloneInterfaceValue(value interface{}) interface{} {
	switch typed := value.(type) {
	case map[string]interface{}:
		return cloneInterfaceMap(typed)
	case []interface{}:
		result := make([]interface{}, len(typed))
		for i, item := range typed {
			result[i] = cloneInterfaceValue(item)
		}
		return result
	default:
		return value
	}
}

func restoreProfile(values map[string]LaunchProfile, name string, old LaunchProfile, existed bool) {
	if existed {
		values[name] = old
	} else {
		delete(values, name)
	}
}

func restoreStringMap(values map[string]map[string]string, name string, old map[string]string, existed bool) {
	if existed {
		values[name] = old
	} else {
		delete(values, name)
	}
}
