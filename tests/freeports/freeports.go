// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package freeports finds ports for tests that run beside other programs.
package freeports

import (
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"testing"
)

// Windows, Linux and macOS give higher ports to outgoing connections.
const first, last = 20000, 32767

var (
	mu   sync.Mutex
	next = first + rand.IntN(last-first)
)

// Range returns size loopback ports in a row that are free now; each caller gets others.
func Range(t testing.TB, size int) (start, end int) {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	for range last - first {
		if next+size > last {
			next = first
		}
		start = next
		next += size
		if free(start, size) {
			return start, start + size - 1
		}
	}
	t.Fatalf("no %d free ports in a row", size)
	return 0, 0
}

func free(start, size int) bool {
	for port := start; port < start+size; port++ {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return false
		}
		_ = listener.Close()
	}
	return true
}
