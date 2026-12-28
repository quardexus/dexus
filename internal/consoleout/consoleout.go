// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package consoleout writes to a console that can block, for example while a user selects text in it.
package consoleout

import (
	"bytes"
	"fmt"
	"io"
	"sync"
	"time"
)

const (
	patience  = 250 * time.Millisecond // a single write that takes longer is blocked
	maxQueued = 1 << 20
)

// Output passes data on in order. Its zero value is ready to use.
type Output struct {
	mu      sync.Mutex
	queue   []chunk // the first one is being written
	size    int
	missing int
	blocked chan struct{} // closed while the console is blocked
	muted   bool
}

type chunk struct {
	to   io.Writer
	data []byte
	done chan struct{}
}

// Write returns when to has the data, or at once while the console is blocked.
func (o *Output) Write(to io.Writer, p []byte) {
	o.mu.Lock()
	if o.muted {
		o.mu.Unlock()
		return
	}
	if len(o.queue) > 0 && o.size+len(p) > maxQueued {
		o.missing += len(p)
		o.mu.Unlock()
		return
	}
	next := chunk{to: to, data: bytes.Clone(p), done: make(chan struct{})}
	if o.missing > 0 {
		next.data = fmt.Appendf(nil, "\n[%d bytes are missing here: the console was blocked]\n%s", o.missing, p)
		o.missing = 0
	}
	o.queue = append(o.queue, next)
	o.size += len(next.data)
	if len(o.queue) == 1 {
		o.blocked = make(chan struct{})
		go o.drain()
	}
	blocked := o.blocked
	o.mu.Unlock()
	select {
	case <-next.done:
	case <-blocked:
	}
}

func (o *Output) drain() {
	o.mu.Lock()
	for len(o.queue) > 0 {
		first, blocked := o.queue[0], o.blocked
		o.mu.Unlock()
		timer := time.AfterFunc(patience, func() { close(blocked) })
		_, _ = first.to.Write(first.data) // a closed console is not the caller's fault
		wasBlocked := !timer.Stop()
		o.mu.Lock()
		if wasBlocked {
			o.blocked = make(chan struct{})
		}
		close(first.done)
		o.size -= len(first.data)
		o.queue[0] = chunk{}
		o.queue = o.queue[1:]
	}
	o.queue = nil
	o.mu.Unlock()
}

// Mute drops everything from now on. When it returns, nothing is being written any more.
func (o *Output) Mute(muted bool) {
	o.mu.Lock()
	o.muted = muted
	var writing chan struct{}
	if muted && len(o.queue) > 0 {
		writing = o.queue[0].done
		for _, waiting := range o.queue[1:] {
			close(waiting.done)
			o.size -= len(waiting.data)
		}
		o.queue = o.queue[:1]
	}
	o.mu.Unlock()
	if writing != nil {
		<-writing
	}
}

// To returns a writer that passes data on to w.
func (o *Output) To(w io.Writer) io.Writer { return target{o, w} }

type target struct {
	output *Output
	to     io.Writer
}

func (t target) Write(p []byte) (int, error) {
	t.output.Write(t.to, p)
	return len(p), nil
}
