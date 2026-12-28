// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"time"
)

// Final states of a task.
const (
	TaskDone      = "done"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"
)

// Run is a task carried by this node: its right to think about it.
type Run struct {
	Task  Task
	Epoch uint64

	c       *contour
	ctx     context.Context
	cancel  context.CancelFunc
	stopped bool
}

// give puts a task into the contour.
func (c *contour) give(t Task) (Task, error) {
	if t.Title == "" && t.Text == "" {
		return t, errors.New("plexus: a task needs a text")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.can(c.n.id, RightCommand) {
		return t, errors.New("plexus: this device may not give orders in this contour")
	}
	if t.On != "" {
		if _, ok := c.m.Active[t.On]; !ok {
			return t, errNoNode
		}
	}
	t.Nonce = randomID("")
	t.ID, t.By, t.At, t.Gens = ownedID("t", c.n.id, t.Nonce), c.n.id, time.Now().UnixMilli(), maps.Clone(c.v.gens)
	return t, c.commit(item{kindTask, t})
}

func (c *contour) counts(w word) bool { return c.m.entitled(w, RightCommand) }

// baton is who carries a task. A holder that may not give orders any more is
// nobody.
func (c *contour) baton(t *taskView) claim {
	for _, last := range slices.Backward(t.claims) {
		if c.counts(last.word) {
			if !c.can(last.Holder, RightCommand) {
				last.Holder = ""
			}
			return last
		}
	}
	return claim{}
}

// finished returns the word that closed a task. A failure of a former holder
// does not count: somebody else went on.
func (c *contour) finished(t *taskView) *Finish {
	for k, last := range slices.Backward(t.finishes) {
		if c.counts(last.word) && (last.State != TaskFailed || last.Epoch >= c.baton(t).Epoch) {
			return &t.finishes[k]
		}
	}
	return nil
}

func (c *contour) progress(t *taskView) []Step {
	return slices.DeleteFunc(slices.Clone(t.steps), func(s Step) bool { return !c.counts(s.word) })
}

func (c *contour) finish(id string, epoch uint64, state, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := c.v.tasks[id]
	if t == nil || !t.known {
		return errors.New("plexus: no such task")
	}
	if c.finished(t) != nil {
		return nil
	}
	if !c.can(c.n.id, RightCommand) {
		return errors.New("plexus: this device may not give orders in this contour")
	}
	return c.commit(item{kindFinish, Finish{Task: id, Epoch: cmp.Or(epoch, c.baton(t).Epoch), State: state, Text: text, At: time.Now().UnixMilli()}})
}

// carry keeps the batons: goes on with own tasks, picks up orphaned ones.
func (c *contour) carry() {
	for _, id := range slices.Sorted(maps.Keys(c.runs)) {
		if t := c.v.tasks[id]; !c.holds(t, c.runs[id].Epoch) || !c.mayCarry(t) {
			c.drop(id)
		}
	}
	if c.behind() > 0 || !c.can(c.n.id, RightCommand) {
		return
	}
	for id, t := range c.v.tasks {
		if !t.known || c.finished(t) != nil || t.On != "" && t.On != c.n.id {
			delete(c.waiting, id)
			continue
		}
		able, last := c.mayCarry(t) && c.n.o.Host.CanCarry(t.Task), c.baton(t)
		if last.Epoch >= maxEpochs {
			continue // no claim could follow; only a person ends this
		}
		if last.Holder == c.n.id {
			if strings.Contains(last.order, "/"+c.own.Launch+"/") || !c.early() {
				c.hold(id, t, last.Epoch, able)
			}
			continue
		}
		// Listen before taking over: somebody may be at it. A task for this
		// device alone, or one given out just now, has nobody to listen for.
		fresh := time.Since(c.born) <= c.n.o.Patience && t.By != c.n.id && t.On != c.n.id && (last.Epoch > 0 || t.At < c.born.UnixMilli())
		if !able || fresh || last.Holder != "" && c.n.sees(c.id, last.Holder) {
			delete(c.waiting, id)
			continue
		}
		since, ok := c.waiting[id]
		if !ok {
			since = time.Now()
			c.waiting[id] = since
		}
		if time.Since(since) < time.Duration(c.rank(id, last.To))*c.n.o.Stagger {
			continue
		}
		delete(c.waiting, id)
		if err := c.commit(item{kindClaim, claim{Task: id, Epoch: last.Epoch + 1}}); err != nil {
			c.n.o.Log("plexus: task %s is not taken: %v", id, err)
		}
	}
}

// mayCarry reports whether this device lets the author of a task work here:
// carrying means acting on this device, so it takes what an order takes.
func (c *contour) mayCarry(t *taskView) bool {
	return c.can(t.By, RightCommand) && (t.By == c.n.id || c.accept && c.can(c.n.id, RightExecute))
}

// untold reports whether the task has an answer to an order that has not come
// here yet: whoever goes on would not know what was done. It does not come at
// all when its author was removed, so the wait has an end.
func (c *contour) untold(task string) (waits bool) {
	for _, i := range c.v.task(task).answered {
		if i.known || !c.vouched(i, task) {
			delete(c.waiting, i.ID)
			continue
		}
		since, ok := c.waiting[i.ID]
		if !ok {
			since = time.Now()
			c.waiting[i.ID] = since
		}
		if time.Since(since) <= 2*c.n.o.Patience { // a silent neighbour may be the first one asked for it
			waits = true
		}
	}
	return waits
}

// vouched reports whether the answer comes from a device that could act then.
func (c *contour) vouched(i *intentView, task string) bool {
	for _, a := range i.answers {
		if a.receipt != nil && a.receipt.Task == task && (c.m.entitled(a.at, RightExecute) || c.m.entitled(a.at, RightCommand)) {
			return true
		}
	}
	return false
}

func (c *contour) holds(t *taskView, epoch uint64) bool {
	last := c.baton(t)
	return c.finished(t) == nil && last.Holder == c.n.id && last.Epoch == epoch
}

// hold keeps a run going while this node has the baton, and gives the baton
// back when there is no model to think with.
func (c *contour) hold(id string, t *taskView, epoch uint64, able bool) {
	if c.runs[id] != nil {
		delete(c.waiting, id)
		return
	}
	if able {
		if since, ok := c.waiting[id]; ok && time.Since(since) < c.n.o.Stagger {
			return // the host has just given up on it; no busy loop
		}
		delete(c.waiting, id)
		r := &Run{Task: t.Task, Epoch: epoch, c: c}
		r.ctx, r.cancel = context.WithCancel(c.ctx)
		c.runs[id] = r
		c.n.wg.Go(func() {
			c.n.o.Host.Carry(r.ctx, r)
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.runs[id] == r {
				c.drop(id)
				c.waiting[id] = time.Now()
			}
		})
		return
	}
	since, ok := c.waiting[id]
	if !ok {
		c.waiting[id] = time.Now()
	} else if time.Since(since) > c.n.o.Patience {
		delete(c.waiting, id)
		_ = c.commit(item{kindClaim, claim{Task: id, Epoch: epoch + 1, Free: true}})
	}
}

func (c *contour) drop(id string) {
	if r := c.runs[id]; r != nil {
		r.stopped = true
		r.cancel()
		delete(c.runs, id)
	}
}

// rank spreads the takeover: every node computes the same line of candidates
// and waits for those before it.
func (c *contour) rank(task string, wanted NodeID) int {
	if wanted == c.n.id {
		return 0
	}
	weight := func(id NodeID) uint64 {
		h := fnv.New64a()
		h.Write([]byte(task + "/" + string(id)))
		return h.Sum64()
	}
	mine, before := weight(c.n.id), 0
	for id := range c.m.Active {
		if id != c.n.id && c.n.sees(c.id, id) && (id == wanted || weight(id) < mine) {
			before++
		}
	}
	return before
}

var errLost = errors.New("plexus: another device carries this task now")

func (r *Run) valid() error {
	if r.stopped || !r.c.holds(r.c.v.tasks[r.Task.ID], r.Epoch) {
		return errLost
	}
	return nil
}

// Contour names the contour of the task.
func (r *Run) Contour() string { return r.c.id }

// Steps returns the saved progress, oldest first.
func (r *Run) Steps() []Step {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	return r.c.progress(r.c.v.tasks[r.Task.ID])
}

// Orders returns everything that was ordered for the task by those who could.
func (r *Run) Orders() []IntentState {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	return snapshots(slices.DeleteFunc(slices.Clone(r.c.v.tasks[r.Task.ID].intents), func(i *intentView) bool { return !r.c.counts(i.at) }))
}

// Save writes progress down. What is not saved is lost when this node goes away.
func (r *Run) Save(text string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if data == nil {
		raw = nil
	}
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	if err := r.valid(); err != nil {
		return err
	}
	n := 1
	for _, s := range r.c.v.tasks[r.Task.ID].steps {
		if s.Epoch == r.Epoch {
			n = max(n, s.N+1)
		}
	}
	return r.c.commit(item{kindStep, Step{Task: r.Task.ID, Epoch: r.Epoch, N: n, Text: text, Data: raw, At: time.Now().UnixMilli()}})
}

// Finish closes the task.
func (r *Run) Finish(state, text string) error {
	return r.c.finish(r.Task.ID, r.Epoch, state, text)
}

// Release gives the task back; to is who should go on, if anyone in particular.
func (r *Run) Release(to NodeID) error {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	if err := r.valid(); err != nil {
		return err
	}
	return r.c.commit(item{kindClaim, claim{Task: r.Task.ID, Epoch: r.Epoch + 1, Free: true, To: to}})
}

// Order asks a node to act for the task and waits for the answer until ctx ends.
func (r *Run) Order(ctx context.Context, a Action) (IntentState, error) {
	r.c.mu.Lock()
	err := r.valid()
	r.c.mu.Unlock()
	if err != nil {
		return IntentState{}, err
	}
	a.Task, a.Epoch = r.Task.ID, r.Epoch
	i, err := r.c.order(a)
	if err != nil || i.State != StateOpen {
		return i, err
	}
	return r.c.wait(ctx, i.ID, a.Session)
}

func snapshots(list []*intentView) []IntentState {
	out := make([]IntentState, 0, len(list))
	for _, i := range slices.SortedFunc(slices.Values(list), compareIntents) {
		out = append(out, i.snapshot())
	}
	return out
}
