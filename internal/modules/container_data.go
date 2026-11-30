// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package modules

import (
	"fmt"
	"path/filepath"

	"github.com/quardexus/dexus/dockerclient"
)

// ModuleContainerDataPending includes historical Docker execution even when
// the configured launch is native now. The caller must hold the module's
// removal lease before using a negative result to authorize data deletion.
func (m *Manager) ModuleContainerDataPending(name string) (bool, error) {
	runtimeConfig, found := m.config.ResolveModule(name)
	if !found {
		return false, fmt.Errorf("module %s not found in config", name)
	}
	directory, err := moduleLeaseDirectory(runtimeConfig.Module)
	if err != nil {
		return false, err
	}
	spec, err := resolveModuleLeaseSpec(name, directory, m.config.Server.ModuleLeaseDir)
	if err != nil {
		return false, err
	}
	if spec.primaryPath == "" {
		return false, nil
	}
	return dockerclient.ModuleDataPending(name, filepath.Dir(spec.primaryPath))
}
