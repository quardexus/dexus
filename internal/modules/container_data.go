// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package modules

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/quardexus/dexus/dockerclient"
	"github.com/quardexus/dexus/internal/config"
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

// DropContainerImage takes back the disk space of the image of a removed module.
func (m *Manager) DropContainerImage(module config.Module) {
	if module.RuntimePolicy == nil || module.RuntimePolicy.Container == nil {
		return
	}
	client, err := dockerclient.New(module.RuntimePolicy.Container.Environment)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	spec, err := resolveModuleLeaseSpec(module.Name, module.RuntimePolicy.AppDir, m.config.Server.ModuleLeaseDir)
	if err != nil {
		return
	}
	client.ForgetModuleImage(ctx, filepath.Dir(spec.primaryPath), module.Name, module.RuntimePolicy.Container.ImageID)
}

// finishContainerCleanup repeats the cleanup that a silent Docker left open. Its
// lease would keep the module from starting like one of another Dexus.
func (m *Manager) finishContainerCleanup(name string) error {
	m.mu.RLock()
	instance := m.modules[name]
	open := instance != nil && instance.Status == StatusError && instance.containerCleanupErr != nil && instance.containerHandle != nil
	m.mu.RUnlock()
	if !open {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), dockerclient.ModuleStopTimeout)
	defer cancel()
	if err := instance.containerHandle.Stop(ctx); err != nil {
		return fmt.Errorf("the container of the last run of module %s is not removed yet: %w", name, err)
	}
	m.mu.Lock()
	instance.containerCleanupErr = nil
	m.releaseInstancePort(instance)
	m.mu.Unlock()
	return closeModuleLease(instance)
}
