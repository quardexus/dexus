// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package freeports

import (
	"net"
	"strconv"
	"testing"
)

func TestRangeSkipsPortsInUseAndDoesNotRepeat(t *testing.T) {
	start, end := Range(t, 3)
	if end != start+2 {
		t.Fatalf("Range(3) = %d-%d", start, end)
	}
	busy, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(end)))
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if free(start, 3) {
		t.Fatal("a range with a port in use counts as free")
	}
	mu.Lock()
	next = start
	mu.Unlock()
	again, _ := Range(t, 3)
	if again <= end && again+2 >= start {
		t.Fatalf("Range returned %d-%d although %d is in use", again, again+2, end)
	}
	other, _ := Range(t, 3)
	if other <= again+2 && other+2 >= again {
		t.Fatalf("Range returned %d twice", other)
	}
}
