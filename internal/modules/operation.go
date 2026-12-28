// SPDX-License-Identifier: BSD-3-Clause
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

// beginStart admits one start of name at a time; Shutdown waits for the returned call.
func (m *Manager) beginStart(name string) (func(), error) {
	m.mu.RLock()
	closing := m.closing
	m.mu.RUnlock()
	if closing {
		return nil, ErrShuttingDown
	}
	releaseOperation := m.lockModuleOperation(name)
	done := make(chan struct{})
	m.mu.Lock()
	closing = m.closing
	if !closing {
		m.starting[name] = done
	}
	m.mu.Unlock()
	if closing {
		releaseOperation()
		return nil, ErrShuttingDown
	}
	return func() {
		m.mu.Lock()
		delete(m.starting, name)
		m.mu.Unlock()
		releaseOperation()
		close(done)
	}, nil
}
