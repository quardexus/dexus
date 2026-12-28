// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package modules

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"
)

func (m *Manager) markStructuredReady(ctx context.Context, instance *ModuleInstance) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.modules[instance.Name] == instance && instance.Status == StatusStarting && ctx.Err() == nil {
		instance.Status = StatusRunning
	}
}

// A bounded root /health response is required for a structured HTTP launch;
// a listening socket alone cannot prove readiness. Redirects are not followed.
func (m *Manager) waitStructuredModuleReady(parent context.Context, instance *ModuleInstance) {
	policy := instance.RuntimePolicy
	if policy.ReadinessKind == "process" {
		m.markStructuredReady(parent, instance)
		return
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(policy.ReadinessTimeoutMS)*time.Millisecond)
	defer cancel()
	transport := &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 250 * time.Millisecond}).DialContext, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	address := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(instance.Port)) + policy.ReadinessPath
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			break
		}
		response, err := client.Do(request)
		if err == nil {
			response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				m.markStructuredReady(ctx, instance)
				return
			}
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	if parent.Err() != nil {
		return
	}
	m.mu.Lock()
	current := m.modules[instance.Name] == instance && instance.Status == StatusStarting
	if current {
		instance.readinessFailed = true
		instance.Status = StatusError
		instance.LastError = fmt.Sprintf("readiness timeout: GET %s did not succeed within %d ms", policy.ReadinessPath, policy.ReadinessTimeoutMS)
	}
	m.mu.Unlock()
	if current && instance.cancel != nil {
		instance.cancel()
	}
}
