// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
)

func TestAllocatePortRejectsReachableListeners(t *testing.T) {
	for _, tc := range []struct {
		name    string
		network string
		address string
	}{
		{"ipv4_loopback", "tcp4", "127.0.0.1:0"},
		{"ipv4_wildcard", "tcp4", "0.0.0.0:0"},
		{"ipv6_dual_stack", "tcp", "[::]:0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen(tc.network, tc.address)
			if err != nil && tc.name == "ipv6_dual_stack" {
				t.Skipf("IPv6 listener unavailable: %v", err)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			port := listener.Addr().(*net.TCPAddr).Port
			endpoint := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))

			// Verify this fixture owns a listener reachable through the exact
			// endpoint the proxy uses. Some systems disable IPv4-mapped IPv6.
			conn, err := net.DialTimeout("tcp", endpoint, 250*time.Millisecond)
			if err != nil && tc.name == "ipv6_dual_stack" {
				t.Skipf("IPv6 listener is not dual stack: %v", err)
			}
			if err != nil {
				t.Fatalf("owned listener is not reachable: %v", err)
			}
			_ = conn.Close()

			manager := NewManager(&config.Config{Server: config.ServerConfig{
				InternalStart: port,
				InternalEnd:   port,
			}})
			if allocated, err := manager.allocatePort(); err == nil || allocated != 0 {
				t.Fatalf("allocated reachable %s listener port %d: got port=%d, err=%v", tc.name, port, allocated, err)
			}
			if len(manager.portRange.used) != 0 {
				t.Fatalf("failed allocation reserved a port: %v", manager.portRange.used)
			}

			// Once our listener closes, the same candidate must be usable;
			// successful allocation still reserves it in manager bookkeeping.
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}
			allocated, err := manager.allocatePort()
			if err != nil || allocated != port {
				t.Fatalf("free candidate was not allocated: got port=%d, err=%v", allocated, err)
			}
			if !manager.portRange.used[port] {
				t.Fatal("successful allocation did not reserve the port")
			}
			if allocated, err := manager.allocatePort(); err == nil || allocated != 0 {
				t.Fatalf("allocated already reserved port: got port=%d, err=%v", allocated, err)
			}
			probe, err := net.Listen("tcp", endpoint)
			if err != nil {
				t.Fatalf("allocation left the free port bound: %v", err)
			}
			_ = probe.Close()
		})
	}
}
