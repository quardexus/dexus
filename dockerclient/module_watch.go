// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"bytes"
	"context"
	"io"
	"time"
)

// watchTimes are the pauses of watching a container; tests shorten them.
type watchTimes struct{ look, again, silence time.Duration }

var watching = watchTimes{look: time.Minute, again: 2 * time.Second, silence: 2 * time.Minute}

// maxLogLine is the longest line of a container kept in one piece.
const maxLogLine = 64 << 10

// Wait returns nil once the container has ended or is gone. Docker may give no
// answer for a while, after a sleep of the computer for example. That says
// nothing about the container, so only a longer silence is an error.
func (h *ModuleHandle) Wait(ctx context.Context) error {
	var silent time.Time
	for {
		// Its end is only a reason to look.
		waiting, cancel := context.WithTimeout(ctx, watching.look)
		_, _ = h.client.read(waiting, "container", "wait", h.record.ContainerID)
		cancel()
		state, err := h.State(ctx)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err == nil && (state == nil || !state.State.Running):
			return nil
		case err == nil:
			silent = time.Time{}
		case silent.IsZero():
			silent = time.Now()
		case time.Since(silent) > watching.silence:
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(watching.again):
		}
	}
}

// ModuleLog hands the log of a container on, each line once.
type ModuleLog struct {
	handle *ModuleHandle
	to     io.Writer
	line   []byte
	cut    bool // the rest of an overlong line is dropped
	// last is the time of the newest line; before is the one at which the
	// present stream began, which repeats the lines of that moment.
	last, before string
}

func (h *ModuleHandle) Log(to io.Writer) *ModuleLog { return &ModuleLog{handle: h, to: to} }

// Follow writes new lines until ctx ends, also after Docker cut the stream.
func (l *ModuleLog) Follow(ctx context.Context) {
	for ctx.Err() == nil {
		l.read(ctx, "--follow")
		select {
		case <-ctx.Done():
		case <-time.After(watching.again):
		}
	}
}

// Rest writes what came after the last line that Follow has seen.
func (l *ModuleLog) Rest(ctx context.Context) {
	l.read(ctx)
	if len(l.line) > 0 { // the app did not end its last line
		l.pass(l.line)
	}
}

func (l *ModuleLog) read(ctx context.Context, options ...string) {
	l.before, l.line, l.cut = l.last, nil, false
	args := append([]string{"container", "logs", "--timestamps", "--tail", "200"}, options...)
	if l.last != "" {
		args = append(args, "--since", l.last)
	}
	c := l.handle.client
	_ = c.stream(ctx, c.Environment.Executable, c.Environment.argv(append(args, l.handle.record.ContainerID)...), l)
}

func (l *ModuleLog) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		part, after, ended := bytes.Cut(rest, []byte("\n"))
		rest = after
		if !l.cut {
			l.line = append(l.line, part[:min(len(part), maxLogLine-len(l.line))]...)
			if ended || len(l.line) == maxLogLine {
				l.pass(bytes.TrimSuffix(l.line, []byte("\r")))
				l.line, l.cut = l.line[:0], true
			}
		}
		l.cut = l.cut && !ended
	}
	return len(p), nil
}

// pass hands on one line of the container. A line without its time is one of
// the Docker CLI itself.
func (l *ModuleLog) pass(line []byte) {
	stamp, _, _ := bytes.Cut(line, []byte(" "))
	at, err := time.Parse(time.RFC3339Nano, string(stamp))
	if err != nil {
		return
	}
	if before, err := time.Parse(time.RFC3339Nano, l.before); err == nil && !at.After(before) {
		return
	}
	l.last = string(stamp)
	_, _ = l.to.Write(append(line[:len(line):len(line)], '\n'))
}
