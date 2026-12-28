// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package modules

import (
	"time"

	"github.com/quardexus/dexus/dockerclient"
)

func moduleInstanceStopTimeout(instance *ModuleInstance) time.Duration {
	if instance != nil && instance.RuntimePolicy != nil && instance.RuntimePolicy.Container != nil {
		return dockerclient.ModuleStopTimeout
	}
	return moduleStopTimeout
}

// ModuleShutdownTimeout reports the largest stop budget among tracked
// instances. Shutdown stops aliases concurrently, so this is not a sum.
// The embedding host still bounds time waiting for an existing start/stop
// operation's lock and its own persistence after module shutdown.
func (m *Manager) ModuleShutdownTimeout() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()
	budget := moduleStopTimeout
	for _, instance := range m.modules {
		if value := moduleInstanceStopTimeout(instance); value > budget {
			budget = value
		}
	}
	return budget
}

func waitModuleStopped(done <-chan struct{}, deadline time.Time) bool {
	if done == nil {
		return true
	}
	// Cleanup may already have completed during a synchronous retry even if
	// its deadline has just elapsed. Positive completion wins over the clock.
	select {
	case <-done:
		return true
	default:
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return false
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
}
