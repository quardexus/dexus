// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import "encoding/json"

// Effects of a call.
const (
	EffectRead        = "read"        // changes nothing, never journaled
	EffectWrite       = "write"       // changes resources of the node
	EffectDestructive = "destructive" // needs a second signature
)

// States of an intent.
const (
	StateOpen     = "open"     // deferred: no receipt yet
	StateApproval = "approval" // waits for a second signature
	StateOK       = "ok"
	StateFailed   = "failed"   // refused by the tool; the receipt says what the resource is now
	StateNews     = "news"     // not executed: the resource changed since the author last saw it
	StateRepeat   = "repeat"   // this step was already done, the old receipt is attached
	StateConflict = "conflict" // the same step came with other content
	StateExpired  = "expired"
	StateDenied   = "denied"
	StateUnknown  = "unknown"  // may have happened; never repeated blindly
	StateAbsent   = "absent"   // looked and found that it did not happen
	StateReverted = "reverted" // was done, but the node's disk went back in time
	StateRecalled = "recalled" // withdrawn by its author before it started
)

// Call is one action a node is asked to perform.
type Call struct {
	Tool string          `json:"tool"`
	Args json.RawMessage `json:"args,omitempty"`
}

// Base is the last receipt of a resource its author has seen.
type Base struct {
	Resource string `json:"r"`
	Gen      uint64 `json:"g"`
	Rev      uint64 `json:"n"`
	Hash     string `json:"h,omitempty"`
}

// Intent is an order to change resources of one node. Until its receipt
// arrives it is the deferred work itself; there is no other queue.
type Intent struct {
	ID      string `json:"id"`
	Nonce   string `json:"nonce"`  // the id is made of it and of the author
	Effect  string `json:"effect"` // the logical step: no holder, attempt or epoch in it
	Task    string `json:"task,omitempty"`
	Epoch   uint64 `json:"epoch,omitempty"`
	By      NodeID `json:"by"`
	Agent   string `json:"agent,omitempty"`
	Owner   NodeID `json:"owner"`
	Call    Call   `json:"call"`
	Base    []Base `json:"base,omitempty"`
	Gen     uint64 `json:"gen,omitempty"`   // generation of the owner as the author knew it
	Heard   uint64 `json:"heard,omitempty"` // the last beat of the owner that had reached the author
	Expires int64  `json:"expires,omitempty"`
	At      int64  `json:"at"`
}

// Link is one position in the chain of receipts of a resource.
type Link struct {
	Resource string `json:"r"`
	Gen      uint64 `json:"g"`
	Rev      uint64 `json:"n"`
	Prev     string `json:"p,omitempty"`
	Digest   string `json:"d,omitempty"` // what the resource is after this step
	Was      string `json:"w,omitempty"` // the first step: what it was before
	Hash     string `json:"h"`
}

// Receipt is the owner's signed answer to an intent.
type Receipt struct {
	Intent string          `json:"intent"`
	Effect string          `json:"effect"`
	Sum    string          `json:"sum"` // what was asked: the answer outlives the order
	Task   string          `json:"task,omitempty"`
	State  string          `json:"state"`
	Links  []Link          `json:"links,omitempty"` // what the action changed
	Now    []Base          `json:"now,omitempty"`   // news: what the resources are at
	Old    string          `json:"old,omitempty"`   // repeat, conflict: the intent that did this step
	Gen    uint64          `json:"gen,omitempty"`   // generation of the owner, then number of the answer:
	N      int             `json:"n"`               // the later answer counts, not the later to arrive
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	At     int64           `json:"at"`
}

// Final reports whether the intent needs nothing more from its owner.
func (r Receipt) Final() bool { return r.State != StateApproval && r.State != StateUnknown }

// Rule says which models a piece of work may use.
type Rule struct {
	Where   string   `json:"where,omitempty"`   // here, contour, cloud, auto; empty is auto
	Private bool     `json:"private,omitempty"` // only models that keep the text on the members' own hardware
	Models  []string `json:"models,omitempty"`  // accepted routes, best first; empty accepts any
	Free    bool     `json:"free,omitempty"`    // never a paid model
}

// Task is work that outlives the node it runs on.
type Task struct {
	ID     string `json:"id"`
	Nonce  string `json:"nonce"` // the id is made of it and of the author
	Title  string `json:"title"`
	Text   string `json:"text"`
	Kind   string `json:"kind,omitempty"` // current or background
	Agent  string `json:"agent,omitempty"`
	Parent string `json:"parent,omitempty"`
	On     NodeID `json:"on,omitempty"` // only this node may carry it
	Rule   Rule   `json:"rule"`
	By     NodeID `json:"by"`
	At     int64  `json:"at"`
	// Gens are the generations of the nodes when the work was given out. An
	// owner that lost its records since then cannot say what it did for it.
	Gens map[NodeID]uint64 `json:"gens,omitempty"`
}

// Step is saved progress of a task: what another node needs to go on.
type Step struct {
	Task  string          `json:"task"`
	Epoch uint64          `json:"epoch"`
	N     int             `json:"n"`
	Text  string          `json:"text"`
	Data  json.RawMessage `json:"data,omitempty"`
	By    NodeID          `json:"by"`
	At    int64           `json:"at"`
	word
}

// Finish closes a task.
type Finish struct {
	Task  string `json:"task"`
	Epoch uint64 `json:"epoch"`
	State string `json:"state"` // done, failed, cancelled
	Text  string `json:"text,omitempty"`
	By    NodeID `json:"by"`
	At    int64  `json:"at"`
	word
}

// word is where something said about a task stands. It counts if its author had
// the right to act when he said it.
type word struct {
	by     NodeID
	era    uint32 // key epoch of the record
	launch string
	seq    uint64
	order  string
}

// Fault is an error a node wants the whole contour to see. Without a text it
// takes back what the same source said before.
type Fault struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Text   string `json:"text"`
	Node   NodeID `json:"node"`
	At     int64  `json:"at"`
}

// Model is one compute offer of a node.
type Model struct {
	Route   string `json:"route"` // provider id on its node, for example local:ollama
	Name    string `json:"name,omitempty"`
	Place   string `json:"place"` // local: on the node's hardware; cloud: the text leaves it
	Paid    bool   `json:"paid,omitempty"`
	Tools   bool   `json:"tools,omitempty"`
	Context int    `json:"context,omitempty"`
	Off     string `json:"off,omitempty"` // why it cannot be used now
}

// Passport is what a node tells about itself.
type Passport struct {
	Name     string          `json:"name,omitempty"`
	OS       string          `json:"os,omitempty"`
	Arch     string          `json:"arch,omitempty"`
	Version  string          `json:"version,omitempty"`
	Models   []Model         `json:"models,omitempty"`
	Schedule json.RawMessage `json:"schedule,omitempty"` // the host's summary of planned work
	Extra    json.RawMessage `json:"extra,omitempty"`
}

type claim struct {
	Task   string `json:"task"`
	Epoch  uint64 `json:"epoch"`
	Holder NodeID `json:"-"` // the author, or nobody when the baton is given back
	Free   bool   `json:"free,omitempty"`
	To     NodeID `json:"to,omitempty"` // who should take a baton given back; only a wish
	word
}

type started struct {
	Intent string `json:"intent"`
	Effect string `json:"effect"`
	Sum    string `json:"sum"`
}

type observed struct {
	Links []Link `json:"links"`
	Cause string `json:"cause"` // first, outside, reverted
}

type generation struct {
	Gen uint64 `json:"gen"`
}

type approval struct {
	Intent string `json:"intent"`
	Sum    string `json:"sum"` // hash of exactly what is approved
	Allow  bool   `json:"allow"`
}

type recall struct {
	Intent string `json:"intent"`
}

// verdict settles an unknown outcome after somebody looked at the real world.
// "It happened" is true for good. "It did not" holds for the doubt it was said
// about: the step may have been done since.
type verdict struct {
	Intent   string `json:"intent"`
	Happened bool   `json:"happened"`
	doubt
}

// doubt is the number of the answer that says "unknown".
type doubt struct {
	Gen uint64 `json:"gen"`
	N   int    `json:"n"`
}

// formerKeys open what was written under a list of devices that was given up:
// everyone else never had them.
type formerKeys struct {
	Keys [][]byte `json:"keys"`
}

// addresses are the ways to reach a node in a sticky contour.
type addresses struct {
	List    []string `json:"list"`
	Expires int64    `json:"expires"`
}

// Record kinds.
const (
	kindTask      = "task"
	kindClaim     = "claim"
	kindStep      = "step"
	kindFinish    = "finish"
	kindIntent    = "intent"
	kindStarted   = "started"
	kindReceipt   = "receipt"
	kindObserved  = "observed"
	kindGen       = "gen"
	kindApproval  = "approval"
	kindRecall    = "recall"
	kindVerdict   = "verdict"
	kindFault     = "fault"
	kindPassport  = "passport"
	kindAddresses = "addresses"
	kindKeys      = "keys"
)
