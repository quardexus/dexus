// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package modules

import "sync"

// moduleOperation serializes lifecycle mutations for one alias. The manager's
// main mutex must stay available to status/log readers while a start or stop is
// waiting on the filesystem, a process, or an embedding-host callback.
type moduleOperation struct {
	mu   sync.Mutex
	refs int
}

func (m *Manager) lockModuleOperation(name string) func() {
	m.operationMu.Lock()
	operation := m.operations[name]
	if operation == nil {
		operation = &moduleOperation{}
		m.operations[name] = operation
	}
	operation.refs++
	m.operationMu.Unlock()

	operation.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			operation.mu.Unlock()
			m.operationMu.Lock()
			operation.refs--
			if operation.refs == 0 && m.operations[name] == operation {
				delete(m.operations, name)
			}
			m.operationMu.Unlock()
		})
	}
}
