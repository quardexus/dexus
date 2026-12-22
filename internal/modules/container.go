// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package modules

import (
	"context"
	"fmt"
	"github.com/quardexus/dexus/dockerclient"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Container execution has its own daemon-side lifecycle. Killing a Docker CLI
// or cancelling its request is never interpreted as terminating the container.
func (m *Manager) runContainerModule(instance *ModuleInstance) {
	var handle *dockerclient.ModuleHandle
	defer func() {
		var cleanupErr error
		if handle != nil {
			cleanupErr = handle.Stop(context.Background())
		}
		m.mu.Lock()
		instance.containerCleanupErr = cleanupErr
		if cleanupErr != nil {
			instance.Status = StatusError
			instance.LastError = "container cleanup outcome unknown: " + cleanupErr.Error()
		} else if instance.ctx.Err() != nil && !instance.readinessFailed {
			instance.Status = StatusStopped
		}
		if cleanupErr == nil {
			m.releaseInstancePort(instance)
			instance.Port = 0
		}
		m.mu.Unlock()
		// Unknown daemon-side effects retain the cross-process removal lease.
		if cleanupErr == nil {
			_ = closeModuleLease(instance)
		}
		close(instance.done)
	}()
	fail := func(err error) {
		m.mu.Lock()
		instance.Status = StatusError
		instance.LastError = err.Error()
		m.mu.Unlock()
	}
	if instance.launchValidator != nil {
		if err := instance.launchValidator(instance.Name); err != nil {
			fail(err)
			return
		}
		if instance.ctx.Err() != nil { // stopped while the host was checking it
			return
		}
	}
	spec := dockerclient.CloneModuleSpec(instance.RuntimePolicy.Container)
	if len(instance.LaunchArgs) > 0 || len(instance.Environment) > 0 {
		fail(fmt.Errorf("container modules do not yet support native launch-profile args/environment; use the structured container policy"))
		return
	}
	client, err := dockerclient.New(spec.Environment)
	if err != nil {
		fail(err)
		return
	}
	client.SetArchiveVerifier(instance.archiveVerifier)
	leaseSpec, err := resolveModuleLeaseSpec(instance.Name, instance.RuntimePolicy.AppDir, m.config.Server.ModuleLeaseDir)
	if err != nil {
		fail(err)
		return
	}
	journalRoot := filepath.Join(filepath.Dir(leaseSpec.primaryPath), "containers")
	handle, err = client.StartModule(instance.ctx, *spec, instance.Name, filepath.Dir(leaseSpec.primaryPath), journalRoot, instance.Port, instance.InitToken, instance.HostEnvironment)
	m.mu.Lock()
	instance.containerHandle = handle
	m.mu.Unlock()
	if err != nil {
		fail(err)
		return
	}
	m.mu.Lock()
	instance.StartTime = time.Now()
	m.mu.Unlock()
	// Both end before the port is released, which another module may get next.
	containerCtx, containerEnded := context.WithCancel(instance.ctx)
	var probes sync.WaitGroup
	defer probes.Wait()
	defer containerEnded()
	probes.Go(func() { m.waitStructuredModuleReady(containerCtx, instance) })
	probes.Go(func() { m.initModule(containerCtx, instance) })
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastLogs := map[string]bool{}
	for {
		select {
		case <-instance.ctx.Done():
			return
		case <-ticker.C:
		}
		state, err := handle.State(instance.ctx)
		if instance.ctx.Err() != nil {
			return
		}
		if err != nil {
			fail(err)
			return
		}
		if state == nil || !state.State.Running {
			fail(fmt.Errorf("module container exited"))
			return
		}
		logs, err := handle.Logs(instance.ctx)
		if err == nil {
			next := map[string]bool{}
			for _, line := range strings.Split(strings.TrimSpace(string(logs)), "\n") {
				if line != "" {
					next[line] = true
					if !lastLogs[line] {
						instance.appendLog(line, "")
					}
				}
			}
			lastLogs = next
		}
	}
}
