// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/quardexus/dexus/internal/ownfile"
)

// Action is an order for a node of the contour.
type Action struct {
	Node    NodeID
	Call    Call
	Step    string // logical name of the step: it is never done twice; empty is a one-off order
	Task    string
	Epoch   uint64
	Agent   string
	Session string        // the conversation whose knowledge of the target counts
	TTL     time.Duration // 0: waits for the node as long as it takes
}

// IntentState is an order together with what its owner answered.
type IntentState struct {
	Intent
	Sum     string   `json:"sum"` // of what is shown; a confirmation repeats it
	State   string   `json:"state"`
	Started bool     `json:"started,omitempty"`
	Changed bool     `json:"changed,omitempty"` // by its author, after it was carried out
	Receipt *Receipt `json:"receipt,omitempty"`
}

func (i *intentView) snapshot() IntentState {
	a := i.answer()
	sum := i.sum()
	return IntentState{Intent: i.Intent, Sum: sum, State: i.state(), Started: a.started, Changed: a.sum != "" && a.sum != sum, Receipt: a.receipt}
}

var (
	errNoNode   = errors.New("plexus: no such device in this contour")
	errNoIntent = errors.New("plexus: no such order")
)

// order writes an intent. If the conversation has not seen the last change of
// the target, nothing is written and the news come back at once.
func (c *contour) order(a Action) (IntentState, error) {
	effect, resources, err := c.plan(a.Node, a.Call)
	if err != nil {
		return IntentState{}, err
	}
	if effect == EffectRead {
		return IntentState{}, errors.New("plexus: a read is not an order")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m.Active[a.Node]; !ok {
		return IntentState{}, errNoNode
	}
	if !c.can(c.n.id, RightCommand) {
		return IntentState{}, errors.New("plexus: this device may not give orders in this contour")
	}
	in := Intent{Nonce: randomID(""), Effect: a.Step, Task: a.Task, Epoch: a.Epoch, By: c.n.id, Agent: a.Agent, Owner: a.Node,
		Call: a.Call, Gen: c.v.gens[a.Node], Heard: c.n.heardOf(c.id, a.Node), At: time.Now().UnixMilli()}
	in.ID = ownedID("i", c.n.id, in.Nonce)
	if in.Effect == "" {
		in.Effect = in.ID
	}
	if !in.fits() {
		return IntentState{}, errLongName
	}
	if a.TTL > 0 {
		in.Expires = in.At + a.TTL.Milliseconds()
	}
	needs := string(a.Node) + in.sum()
	resources = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(resources), c.needs[needs]...))))
	seen, stale := c.sight(a.Session), a.Task != "" && c.untold(a.Task)
	why := "Not sent: the target changed since it was last seen."
	if stale {
		why = "Not sent: a step of this task was done that this device does not know in full yet."
	}
	for _, r := range resources {
		now := c.v.head(a.Node, r).base()
		last, ok := seen[string(a.Node)+r]
		switch {
		case ok && last.Told && last.after(now):
			stale = true // what changed is still on its way here
		case ok && last.after(now):
			now = last.Base // it looked at the device itself: that is newer than the records so far
		default:
			stale = stale || ok && last.Base != now
			seen[string(a.Node)+r] = glance{Base: now}
		}
		in.Base = append(in.Base, now)
	}
	if stale {
		r := Receipt{Intent: in.ID, Effect: in.Effect, Task: in.Task, State: StateNews, Now: in.Base,
			Error: why, At: in.At}
		return IntentState{Intent: in, Sum: in.sum(), State: StateNews, Receipt: &r}, nil
	}
	if err := c.commit(item{kindIntent, in}); err != nil {
		return IntentState{}, err
	}
	return c.v.intents[in.ID].snapshot(), nil
}

const maxSessions = 256

var errLongName = fmt.Errorf("plexus: a name in the order is longer than %d bytes", maxWord)

// plan asks the host what a call does. The names of the resources go into the
// receipt, so they have a limit.
func (c *contour) plan(on NodeID, call Call) (string, []string, error) {
	effect, resources, err := c.n.o.Host.Plan(on, call)
	if err == nil && (len(resources) > maxResources || slices.ContainsFunc(resources, func(r string) bool { return len(r) > maxWord })) {
		err = errLongName
	}
	return effect, resources, err
}

func (l Link) base() Base { return Base{l.Resource, l.Gen, l.Rev, l.Hash} }

func (b Base) after(other Base) bool {
	return cmp.Or(cmp.Compare(b.Gen, other.Gen), cmp.Compare(b.Rev, other.Rev)) > 0
}

// sighting is what a conversation saw last. It outlives a restart: an order
// must not run over a change its author was not told about.
type sighting struct {
	At   int64             `json:"at"`
	Seen map[string]glance `json:"seen"`
}

// glance is where a resource was when a conversation saw it.
type glance struct {
	Base
	Told bool `json:"told,omitempty"` // it only heard that there is a change
}

func (c *contour) sight(session string) map[string]glance {
	if session == "" {
		return map[string]glance{}
	}
	s := c.sightings[session]
	if s == nil {
		if len(c.sightings) >= maxSessions {
			oldest := ""
			for id, other := range c.sightings {
				if oldest == "" || other.At < c.sightings[oldest].At {
					oldest = id
				}
			}
			delete(c.sightings, oldest) // it starts from what it sees next
		}
		s = &sighting{Seen: map[string]glance{}}
		c.sightings[session] = s
	}
	s.At, c.unsaved = time.Now().UnixMilli(), true
	return s.Seen
}

func (c *contour) sightingsPath() string { return filepath.Join(c.dir, "seen") }

func (c *contour) loadSightings() {
	c.sightings = map[string]*sighting{}
	sealed, err := os.ReadFile(c.sightingsPath())
	if os.IsNotExist(err) {
		return
	}
	var raw []byte
	if err == nil {
		raw, err = c.n.o.Reveal(sealed)
	}
	if err == nil {
		err = json.Unmarshal(raw, &c.sightings)
	}
	if err != nil {
		c.n.o.Log("plexus: what the conversations saw is lost: %v", err)
	}
	maps.DeleteFunc(c.sightings, func(_ string, s *sighting) bool { return s == nil || s.Seen == nil })
}

func (c *contour) saveSightings() {
	c.unsaved, c.saved = false, time.Now()
	raw, err := json.Marshal(c.sightings)
	if err == nil {
		raw, err = c.n.o.Protect(raw)
	}
	if err == nil {
		err = ownfile.Write(c.sightingsPath(), raw)
	}
	if err != nil {
		c.n.o.Log("plexus: what the conversations saw is not saved: %v", err)
	}
}

// digest remembers what an answer told the conversation.
func (c *contour) digest(session string, i IntentState) {
	r := i.Receipt
	if r == nil {
		return
	}
	seen := c.sight(session)
	for _, l := range r.Links {
		seen[string(i.Owner)+l.Resource] = glance{Base: l.base()}
	}
	for _, b := range r.Now {
		seen[string(i.Owner)+b.Resource] = glance{b, true}
	}
	if r.State == StateNews {
		var touched []string
		for _, b := range r.Now {
			touched = append(touched, b.Resource)
		}
		if len(c.needs) >= maxSessions {
			clear(c.needs)
		}
		c.needs[string(i.Owner)+i.sum()] = touched
	}
}

// wait returns when the owner answered, or with the open order when ctx ends.
func (c *contour) wait(ctx context.Context, id, session string) (IntentState, error) {
	for {
		c.mu.Lock()
		i := c.v.intents[id]
		if i == nil || !i.known {
			c.mu.Unlock()
			return IntentState{}, errNoIntent
		}
		s, changed := i.snapshot(), c.changed
		if s.State != StateOpen {
			c.digest(session, s)
			c.mu.Unlock()
			return s, nil
		}
		c.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return s, nil
		case <-c.ctx.Done():
			return s, c.ctx.Err()
		}
	}
}

func (c *contour) known(id string) (*intentView, error) {
	if i := c.v.intents[id]; i != nil && i.known {
		return i, nil
	}
	return nil, errNoIntent
}

// recall withdraws an order of this node that has not been started.
func (c *contour) recall(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	i, err := c.known(id)
	if err != nil {
		return err
	}
	if i.By != c.n.id {
		return errors.New("plexus: only the device that gave the order can withdraw it")
	}
	if a := i.answer(); a.started || a.receipt != nil && a.receipt.State != StateApproval {
		return fmt.Errorf("plexus: too late, the order is %s", i.state())
	}
	return c.commit(item{kindRecall, recall{id}})
}

// approve signs exactly the order that was shown, or refuses it.
func (c *contour) approve(id, sum string, allow bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	i, err := c.known(id)
	if err != nil {
		return err
	}
	if !c.can(c.n.id, RightApprove) {
		return errors.New("plexus: this device may not confirm orders")
	}
	if s := i.state(); s != StateOpen && s != StateApproval {
		return fmt.Errorf("plexus: too late, the order is %s", s)
	}
	if allow && i.By == c.n.id && i.Owner != c.n.id {
		return errors.New("plexus: the second signature must come from another device")
	}
	if sum != i.sum() {
		return errors.New("plexus: its author has changed the order since it was shown; look at it again")
	}
	return c.commit(item{kindApproval, approval{id, sum, allow}})
}

// decide settles an unknown outcome after somebody looked at the real world.
func (c *contour) decide(id string, happened bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	i, err := c.known(id)
	if err != nil {
		return err
	}
	if !c.can(c.n.id, RightApprove) {
		return errors.New("plexus: this device may not confirm orders")
	}
	if i.state() != StateUnknown {
		return fmt.Errorf("plexus: the outcome is known: %s", i.state())
	}
	r := i.answer().receipt
	return c.commit(item{kindVerdict, verdict{id, happened, doubt{r.Gen, r.N}}})
}

// read runs a call that changes nothing on this node for a member.
func (c *contour) read(ctx context.Context, by Caller, call Call) (json.RawMessage, []Base, error) {
	c.mu.Lock()
	allowed := c.can(by.Node, RightCommand) && (by.Node == c.n.id || c.accept && c.can(c.n.id, RightExecute))
	c.mu.Unlock()
	if !allowed {
		return nil, nil, errors.New("plexus: this device does not take orders from there")
	}
	effect, resources, err := c.plan(c.n.id, call)
	if err != nil {
		return nil, nil, err
	}
	if effect != EffectRead {
		return nil, nil, errNotRead
	}
	// The answer must not be older than the change it is compared with later.
	c.mu.Lock()
	settled := !slices.ContainsFunc(resources, func(r string) bool { _, waits := c.unchecked[r]; return waits })
	c.mu.Unlock()
	if len(resources) > 0 && settled && c.n.acquire(resources) {
		c.compare(c.look(resources))
		c.n.release(resources)
	}
	c.mu.Lock()
	var at []Base
	for _, r := range resources {
		at = append(at, c.v.head(c.n.id, r).base())
	}
	c.mu.Unlock()
	out := c.n.o.Host.Execute(ctx, by, call)
	if out.Error != "" {
		return out.Result, at, errors.New(out.Error)
	}
	return out.Result, at, nil
}

var errNotRead = errors.New("plexus: this call changes the device; send it as an order")
