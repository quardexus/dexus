// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"encoding/json"
)

// Answers of Host.Done.
const (
	CannotTell = iota
	Happened
	NotHappened
)

// Caller is who asks this node to act.
type Caller struct {
	Contour string
	Node    NodeID
	Agent   string
	Task    string
	Intent  string // empty for a read
}

// Outcome is what a call led to.
type Outcome struct {
	Result  json.RawMessage
	Error   string
	Changed bool // with Error: something may have changed all the same
	Unknown bool // nobody can say whether it happened
}

// Host is the application. It knows the tools; the layer decides whether and
// when they run.
type Host interface {
	// Plan tells what a call does, before anything is written down: its effect
	// and the resources it changes. A write that touches nothing shared, such
	// as a message, names no resources. For a call to another node it is a
	// guess: that node plans the call again and its word counts. It must be
	// quick and must not call the layer back.
	Plan(on NodeID, call Call) (effect string, resources []string, err error)
	// Look returns a digest of a resource of this node as it is now, or an
	// empty string when it cannot tell.
	Look(ctx context.Context, resource string) string
	// Done looks whether the outcome of a call is already there.
	Done(ctx context.Context, call Call) int
	// Execute performs a call on this node.
	Execute(ctx context.Context, by Caller, call Call) Outcome
	// CanCarry reports whether this node has a model the task may use.
	CanCarry(task Task) bool
	// Carry works on a task until it is finished, given back or ctx ends.
	Carry(ctx context.Context, run *Run)
	// Infer answers a model request of another node; emit passes the text on
	// while it is being written.
	Infer(ctx context.Context, by Caller, request json.RawMessage, emit func(text string)) (json.RawMessage, error)
	// Blob opens content this node offers to the members of a contour.
	Blob(ctx context.Context, by Caller, name string) (Blob, error)
	// Changed is called after the picture of a contour changed.
	Changed(contour string)
}

// Blob is readable content of a known size.
type Blob interface {
	ReadAt(p []byte, off int64) (int, error)
	Size() int64
	Close() error
}
