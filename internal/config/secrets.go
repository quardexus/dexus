// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Secrets keeps the secret environment variables of the modules. Without one of
// the host they lie in an owner-only file beside the configuration. Its methods
// run while the configuration is locked, so they must not call the engine.
type Secrets interface {
	// Names lists the variables of a module, also those that cannot be read now.
	Names(module string) []string
	// Values returns what the module is started with; the error says what of it
	// is missing.
	Values(module string) (map[string]string, error)
	// Change sets variables and deletes those with a nil value. After an error
	// nothing has changed.
	Change(module string, changes map[string]*string) error
	// Forget deletes all variables of a removed module.
	Forget(module string) error
}

const secretStoreVersion = 1

type secretStore struct {
	Version int `json:"version"`
	// AdminToken is retained for compatibility with versions that generated a
	// gateway token automatically. Current versions do not apply it implicitly.
	AdminToken string                       `json:"admin_token,omitempty"`
	Apps       map[string]map[string]string `json:"apps"`
}

// secretsFile is the store of a Dexus on its own. An empty path keeps it in memory.
type secretsFile struct {
	path       string
	adminToken string
	apps       map[string]map[string]string
}

func secretsPathForConfig(filename string) string {
	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)
	if base == "" {
		base = filename
	}
	return base + ".secrets.json"
}

func openSecretsFile(path string) (*secretsFile, error) {
	f := &secretsFile{path: path, apps: map[string]map[string]string{}}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return f, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read app secrets: %w", err)
	}
	var store secretStore
	if err := json.Unmarshal(data, &store); err != nil {
		return nil, fmt.Errorf("parse app secrets: %w", err)
	}
	if store.Version != secretStoreVersion {
		return nil, fmt.Errorf("unsupported app secrets version %d", store.Version)
	}
	for module, values := range store.Apps {
		if err := validateRuntimeCollections(nil, nil, values); err != nil {
			return nil, fmt.Errorf("invalid secret profile %q: %w", module, err)
		}
		f.apps[module] = values
	}
	f.adminToken = strings.TrimSpace(store.AdminToken)
	return f, nil
}

func (f *secretsFile) Names(module string) []string {
	return slices.Sorted(maps.Keys(f.apps[module]))
}

func (f *secretsFile) Values(module string) (map[string]string, error) { return f.apps[module], nil }

func (f *secretsFile) Change(module string, changes map[string]*string) error {
	values := maps.Clone(f.apps[module])
	if values == nil {
		values = map[string]string{}
	}
	for name, value := range changes {
		if value == nil {
			delete(values, name)
		} else {
			values[name] = *value
		}
	}
	return f.replace(module, values)
}

func (f *secretsFile) Forget(module string) error { return f.replace(module, nil) }

// replace keeps memory as the file is, also when the write fails.
func (f *secretsFile) replace(module string, values map[string]string) error {
	apps := map[string]map[string]string{}
	maps.Copy(apps, f.apps)
	if len(values) == 0 {
		delete(apps, module)
	} else {
		apps[module] = values
	}
	err := f.write(apps)
	if err == nil || writeWasCommitted(err) {
		f.apps = apps
	}
	return err
}

func (f *secretsFile) write(apps map[string]map[string]string) error {
	if f.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(secretStore{Version: secretStoreVersion, AdminToken: f.adminToken, Apps: apps}, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal app secrets: %w", err)
	}
	if err := atomicWriteFileWithOptions(f.path, append(data, '\n'), 0o600, atomicWriteOptions{AllowCreate: true, Secret: true}); err != nil {
		return fmt.Errorf("write app secrets: %w", err)
	}
	return nil
}
