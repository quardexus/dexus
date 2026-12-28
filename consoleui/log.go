// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package consoleui

import (
	"slices"
	"strings"
	"sync"
)

const maxLogLines = 500

// Log keeps the newest lines a host writes to it, for the interface to show.
type Log struct {
	mu       sync.Mutex
	lines    []string
	part     string
	warnings int
}

func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	lines := strings.Split(l.part+string(p), "\n")
	l.part = lines[len(lines)-1]
	for _, line := range lines[:len(lines)-1] {
		if strings.Contains(line, "[WARNING]") || strings.Contains(line, "[ERROR]") {
			l.warnings++
		}
		l.lines = append(l.lines, line)
	}
	if extra := len(l.lines) - maxLogLines; extra > 0 {
		l.lines = slices.Delete(l.lines, 0, extra)
	}
	return len(p), nil
}

// snapshot returns the lines and how many warnings and errors there were so far.
func (l *Log) snapshot() ([]string, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines), l.warnings
}
