// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package consoleout

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// console is blocked until open is closed; a nil open never blocks.
type console struct {
	open    chan struct{}
	entered chan struct{}
	mu      sync.Mutex
	text    bytes.Buffer
}

func newBlockedConsole() *console {
	return &console{open: make(chan struct{}), entered: make(chan struct{}, 1)}
}

func (c *console) Write(p []byte) (int, error) {
	if c.open != nil {
		select {
		case c.entered <- struct{}{}:
		default:
		}
		<-c.open
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.Write(p)
}

func (c *console) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String()
}

func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not finish", what)
	}
}

func awaitText(t *testing.T, c *console, want string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); c.String() != want; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the console shows %.300q, want %.300q", c.String(), want)
		}
	}
}

func TestAnOpenConsoleHasTheDataWhenWriteReturns(t *testing.T) {
	var output Output
	c := &console{}
	want := ""
	line := []byte("line 0\n")
	for i := range 500 {
		line[5] = byte('0' + i%10) // the caller reuses its buffer
		want += string(line)
		if n, err := output.To(c).Write(line); n != len(line) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
		if got := c.String(); got != want {
			t.Fatalf("after line %d the console shows %q", i, got)
		}
	}
}

func TestParallelWritersKeepTheirLinesWhole(t *testing.T) {
	var output Output
	c := &console{}
	var writers sync.WaitGroup
	for w := range 8 {
		writers.Go(func() {
			for i := range 200 {
				output.Write(c, fmt.Appendf(nil, "writer %d line %d\n", w, i))
			}
		})
	}
	writers.Wait()
	next := map[int]int{}
	for _, line := range strings.Split(strings.TrimSpace(c.String()), "\n") {
		var w, i int
		if _, err := fmt.Sscanf(line, "writer %d line %d", &w, &i); err != nil || i != next[w] {
			t.Fatalf("line %q, want line %d of its writer", line, next[w])
		}
		next[w]++
	}
	if len(next) != 8 || next[0] != 200 {
		t.Fatalf("lines per writer: %v", next)
	}
}

func TestABlockedConsoleGetsEverythingLater(t *testing.T) {
	var output Output
	c := newBlockedConsole()
	want := ""
	within(t, "writing to a blocked console", func() {
		for i := range 2000 { // one wait for each would take minutes
			line := fmt.Sprintf("line %d\n", i)
			want += line
			output.Write(c, []byte(line))
		}
	})
	if c.String() != "" {
		t.Fatal("the console is not blocked")
	}
	close(c.open)
	awaitText(t, c, want)
	output.Write(c, []byte("after\n"))
	if got := c.String(); got != want+"after\n" {
		t.Fatal("a console that is open again does not have the data when Write returns")
	}
}

// Many writers on a slow console wait for their turn as before; nothing is queued beyond that or lost.
func TestASlowConsoleIsNotTakenForABlockedOne(t *testing.T) {
	var output Output
	c := &slowConsole{}
	var writers sync.WaitGroup
	for range 20 {
		writers.Go(func() {
			for range 3 {
				output.Write(c, bytes.Repeat([]byte("x"), maxQueued/30))
			}
		})
	}
	writers.Wait()
	if c.size != 60*(maxQueued/30) {
		t.Fatalf("the console got %d bytes when the writers were done", c.size)
	}
}

type slowConsole struct{ size int }

func (c *slowConsole) Write(p []byte) (int, error) {
	time.Sleep(patience / 10)
	c.size += len(p)
	return len(p), nil
}

func TestTheQueueIsBoundedAndSaysWhatIsMissing(t *testing.T) {
	var output Output
	c := newBlockedConsole()
	part := bytes.Repeat([]byte("x"), 1<<16)
	within(t, "writing to a blocked console", func() {
		for range 100 {
			output.Write(c, part)
		}
	})
	output.mu.Lock()
	size := output.size
	output.mu.Unlock()
	if size > maxQueued {
		t.Fatalf("%d bytes are queued", size)
	}
	close(c.open)
	awaitText(t, c, strings.Repeat("x", size))
	output.Write(c, []byte("after\n"))
	want := fmt.Sprintf("%s\n[%d bytes are missing here: the console was blocked]\nafter\n", strings.Repeat("x", size), 100*len(part)-size)
	awaitText(t, c, want)

	large := bytes.Repeat([]byte("y"), maxQueued+1)
	output.Write(c, large)
	awaitText(t, c, want+string(large))
}

func TestNothingIsWrittenOnceMuteHasReturned(t *testing.T) {
	var output Output
	c := newBlockedConsole()
	var writers sync.WaitGroup
	writers.Go(func() { output.Write(c, []byte("in progress\n")) })
	<-c.entered
	writers.Go(func() { output.Write(c, []byte("queued\n")) })
	within(t, "the second write", func() {
		for queued := 0; queued < 2; time.Sleep(time.Millisecond) {
			output.mu.Lock()
			queued = len(output.queue)
			output.mu.Unlock()
		}
	})

	muted := make(chan struct{})
	go func() { defer close(muted); output.Mute(true) }()
	select {
	case <-muted:
		t.Fatal("Mute returned while a write was in progress")
	case <-time.After(2 * patience):
	}
	within(t, "the writers", writers.Wait)
	close(c.open)
	within(t, "Mute", func() { <-muted })
	output.Write(c, []byte("while muted\n"))
	time.Sleep(50 * time.Millisecond)
	if got := c.String(); got != "in progress\n" {
		t.Fatalf("the console shows %q", got)
	}
	output.Mute(false)
	output.Write(c, []byte("after\n"))
	if got := c.String(); got != "in progress\nafter\n" {
		t.Fatalf("the console shows %q", got)
	}
}
