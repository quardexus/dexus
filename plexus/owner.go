// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// early reports whether this device may not know yet what it did before it
// started: first it hears everyone out, but waits for nobody longer than for a
// silent neighbour.
func (c *contour) early() bool {
	if time.Since(c.born) > c.n.o.Patience {
		return false
	}
	for id := range c.m.Active {
		if id != c.n.id && !c.met[id] {
			return true
		}
	}
	for l, offers := range c.offers {
		for feed, count := range offers {
			if have := c.j.length(feed); l.alive() && count > have && c.m.accepts(feed.Author, feed.Launch, have+1) {
				return true
			}
		}
	}
	return false
}

// inquire asks the members that others lead to what they have of this device
// beyond its own records.
func (c *contour) inquire() {
	for id := range c.m.Active {
		if id != c.n.id && !c.met[id] && c.n.sees(c.id, id) {
			c.inquireOf(id)
		}
	}
}

func (c *contour) inquireOf(id NodeID) {
	if c.inquired[id] {
		return
	}
	c.inquired[id] = true
	mine := map[string]uint64{}
	for feed, count := range c.j.heads() {
		if feed.Author == c.n.id {
			mine[feed.Launch] = count
		}
	}
	c.n.wg.Go(func() {
		ctx, cancel := context.WithTimeout(c.ctx, c.n.o.Patience)
		defer cancel()
		raw, err := c.n.call(ctx, c, id, "mine", mine, nil)
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.inquired, id)
		var last []signed
		if err != nil || json.Unmarshal(raw, &last) != nil {
			return
		}
		for _, doc := range last {
			// My own signature proves it; nobody else can stop me with a claim.
			if h, err := readHeader(doc, c.id); err == nil && h.Author == c.n.id && c.lost(h.Launch, h.Seq) {
				c.mark.Feeds[h.Launch] = max(c.mark.Feeds[h.Launch], h.Seq)
			}
		}
		c.met[id] = true
		c.poke()
	})
}

// serveOwn starts the work that waits for this node, oldest first.
func (c *contour) serveOwn() {
	if c.behind() > 0 {
		return // first get my own records back, or a human says they are lost
	}
	if c.keys[c.m.Epoch] == nil || c.expelledSelf() {
		return // an answer could not be written down
	}
	if c.restored {
		c.restored = false
		for _, chain := range c.v.chains {
			if chain.owner == c.n.id && chain.head.Digest != "" {
				c.unchecked[chain.head.Resource] = time.Time{}
			}
		}
	}
	for _, i := range c.v.begun {
		// The order itself was lost with my records and nobody brought it back.
		if a := i.answerOf(c.n.id); !i.known && time.Since(c.born) > c.n.o.Patience {
			c.owe(item{kindReceipt, Receipt{Intent: i.ID, Effect: a.effect, Sum: a.sum, State: StateUnknown, Gen: c.v.gens[c.n.id], N: 1,
				Error: "This device stopped in the middle of the action and lost the order.", At: time.Now().UnixMilli()}})
		}
	}
	var open []*intentView
	early, fresh := c.early(), false
	waits := func(i *intentView) bool { return early && !c.n.thisStart(i.Heard) } // somebody may know that it is done
	for _, i := range slices.SortedFunc(maps.Values(c.v.open), compareIntents) {
		if c.running[i.ID] || time.Now().Before(c.later[i.ID]) {
			continue
		}
		if waits(i) {
			open = append(open, i)
			continue
		}
		fresh = true
		delete(c.later, i.ID)
		if i.Task != "" && !c.v.task(i.Task).known && !c.waited(i) {
			continue // the task says how old the order is
		}
		// What was interrupted explains the disk better than an outside change.
		if a := i.answer(); a.started && a.receipt == nil || a.receipt != nil && a.receipt.State == StateUnknown {
			c.settle(i, a)
			continue
		}
		open = append(open, i)
	}
	if early && !fresh {
		return
	}
	blocked := c.compareUnchecked()
	for _, i := range open {
		if waits(i) {
			_, resources, _ := c.plan(c.n.id, i.Call)
			for _, r := range resources {
				blocked[r] = true
			}
			continue
		}
		if text := c.forbidden(i); text != "" { // before the host looks at it
			c.owe(c.answerTo(i, StateDenied, text))
			continue
		}
		effect, resources, err := c.plan(c.n.id, i.Call)
		if err != nil {
			c.owe(c.answerTo(i, StateFailed, err.Error()))
			continue
		}
		refusal, wait := c.refusal(i, effect)
		if refusal != nil {
			c.owe(*refusal)
			continue
		}
		if wait {
			continue
		}
		if slices.ContainsFunc(resources, func(r string) bool { return blocked[r] }) || !c.n.acquire(resources) {
			for _, r := range resources {
				blocked[r] = true // a later intent must not overtake this one
			}
			continue
		}
		c.running[i.ID] = true
		checked := *i // its author can write another order under the same number
		c.n.wg.Go(func() { c.serve(i, &checked, resources) })
	}
}

func compareIntents(a, b *intentView) int {
	return cmp.Or(cmp.Compare(a.At, b.At), cmp.Compare(a.ID, b.ID))
}

// waited reports whether the task of an order had its time to arrive. A device
// let in without the history never learns about older ones.
func (c *contour) waited(i *intentView) bool {
	since, ok := c.waiting[i.ID]
	if !ok {
		c.waiting[i.ID] = time.Now()
		return false
	}
	return time.Since(since) > c.n.o.Patience
}

const maxErrorBytes = 4 << 10

// clip cuts a text without leaving half a letter.
func clip(text string, limit int) string {
	return strings.ToValidUTF8(text[:min(len(text), limit)], "")
}

func (c *contour) answerTo(i *intentView, state, text string) item {
	r := Receipt{Intent: i.ID, Effect: i.Effect, Sum: i.sum(), Task: i.Task, State: state, Error: clip(text, maxErrorBytes), Gen: c.v.gens[c.n.id], N: 1, At: time.Now().UnixMilli()}
	if last := i.answer().receipt; last != nil {
		r.N = last.N + 1
	}
	return item{kindReceipt, r}
}

// forbidden says why the author may not order anything here.
func (c *contour) forbidden(i *intentView) string {
	switch {
	case !c.can(i.By, RightCommand):
		return "The author may not give orders in this contour."
	case i.By != c.n.id && !c.accept:
		return "This device does not take orders from other devices now."
	case i.By != c.n.id && !c.can(c.n.id, RightExecute):
		return "This device may not execute orders in this contour."
	}
	return ""
}

// refusal answers an intent that must not run. wait means: not decided yet.
func (c *contour) refusal(i *intentView, effect string) (answer *item, wait bool) {
	no := func(state, text string) (*item, bool) {
		it := c.answerTo(i, state, text)
		return &it, false
	}
	for _, other := range c.v.effects[effectKey(i.Owner, i.Effect)] {
		if other == i {
			continue
		}
		a := other.answerOf(c.n.id)
		if c.running[other.ID] || a.started && a.receipt == nil {
			return nil, true
		}
		if r := a.receipt; r != nil && (r.State == StateOK || r.State == StateUnknown) {
			state, text := StateRepeat, "This step was already done."
			if r.State == StateUnknown {
				text = "This step was already started and its outcome is unknown."
			}
			if a.sum != i.sum() {
				state, text = StateConflict, "This step was already done with other content."
			}
			it := c.answerTo(i, state, text)
			receipt := it.data.(Receipt)
			receipt.Old, receipt.Result = other.ID, r.Result
			it.data = receipt
			return &it, false
		}
	}
	if t := c.v.tasks[i.Task]; i.Task != "" && t != nil {
		if i.Epoch > 0 && i.Epoch < c.baton(t).Epoch {
			return no(StateDenied, "Another device carries this task now.")
		}
		if f := c.finished(t); f != nil && f.State == TaskCancelled {
			return no(StateDenied, "The task was cancelled.")
		}
	}
	if i.Expires != 0 && time.Now().UnixMilli() > i.Expires {
		return no(StateExpired, "The order expired before this device could run it.")
	}
	if effect != EffectDestructive {
		return nil, false
	}
	allowed := false
	for node, a := range i.approved {
		// The second signature comes from another device than the order.
		if !c.can(node, RightApprove) || a.Sum != i.sum() || node == i.By && i.By != i.Owner {
			continue
		}
		if !a.Allow {
			return no(StateDenied, fmt.Sprintf("Refused on %s.", c.m.Active[node].Name))
		}
		allowed = true
	}
	if allowed {
		return nil, false
	}
	if i.answer().receipt == nil {
		return no(StateApproval, "Waits for a confirmation on another device.")
	}
	return nil, true
}

func (l Link) next(digest, intent, state string) Link {
	n := Link{Resource: l.Resource, Gen: l.Gen, Rev: l.Rev + 1, Prev: l.Hash, Digest: digest}
	n.Hash = linkHash(n, intent, state)
	return n
}

func (c *contour) look(resources []string) map[string]string {
	now := make(map[string]string, len(resources))
	for _, r := range resources {
		now[r] = c.n.o.Host.Look(c.ctx, r)
	}
	return now
}

// links moves the chains of the resources one step on. before is what they were,
// where it is known.
func (c *contour) links(resources []string, before, now map[string]string, intent, state string) []Link {
	out := make([]Link, 0, len(resources))
	for _, r := range resources {
		l := c.v.head(c.n.id, r).next(now[r], intent, state)
		if l.Rev == 1 {
			l.Was = before[r]
		}
		out = append(out, l)
	}
	return out
}

// undone is a step that an older state of its resource may have taken back.
type undone struct {
	i        *intentView
	resource string
}

// lostSteps lists what was done on a resource after it looked like digest. If it
// never did, somebody went on from here and nothing is lost. It is not sure while
// an order behind such a change is unknown.
func (c *contour) lostSteps(r, digest string) (lost []undone, sure bool) {
	log := c.v.chain(c.n.id, r).log
	from := len(log)
	for k, step := range log {
		if step.Was == digest && digest != "" {
			from = k
		}
		if step.Digest == digest && digest != "" {
			from = k + 1
		}
	}
	sure = true
	for _, step := range slices.Backward(log[from:]) {
		if step.intent == "" {
			continue
		}
		if i := c.v.intents[step.intent]; i == nil || !i.known {
			sure = false
		} else if i.state() == StateOK {
			lost = append(lost, undone{i, r})
		}
	}
	return lost, sure
}

// noticeOutside writes down changes nobody ordered through the contour and
// returns the steps that are possibly not there any more.
func (c *contour) noticeOutside(now map[string]string) []undone {
	var links []Link
	var lost []undone
	for _, r := range slices.Sorted(maps.Keys(now)) {
		head := c.v.head(c.n.id, r)
		if head.Digest == "" || now[r] == "" || head.Digest == now[r] {
			continue
		}
		steps, _ := c.lostSteps(r, now[r])
		lost = append(lost, steps...)
		links = append(links, head.next(now[r], "", "outside"))
	}
	if len(links) > 0 {
		c.owe(item{kindObserved, observed{links, "outside"}})
	}
	return lost
}

// compare holds what the receipts say against what is there now. The caller
// holds the resources, not the lock.
func (c *contour) compare(now map[string]string) {
	c.mu.Lock()
	lost := c.noticeOutside(now)
	c.mu.Unlock()
	c.revert(lost, now)
}

// compareReturned puts the comparison off while the order behind a missing
// change is on its way: own records may come back before those of the author.
func (c *contour) compareReturned(r string) bool {
	now := c.look([]string{r})
	c.mu.Lock()
	head := c.v.head(c.n.id, r)
	_, sure := c.lostSteps(r, now[r])
	if later := now[r] != "" && head.Digest != now[r] && !sure && time.Since(c.returned) < c.n.o.Patience; later {
		c.unchecked[r] = time.Now().Add(time.Second)
		c.mu.Unlock()
		return false
	}
	c.mu.Unlock()
	c.compare(now)
	return true
}

func (c *contour) revert(lost []undone, now map[string]string) {
	for _, u := range lost {
		if c.n.o.Host.Done(c.ctx, u.i.Call) != NotHappened {
			continue
		}
		c.mu.Lock()
		if u.i.state() == StateOK {
			back := c.answerTo(u.i, StateReverted, "The device went back to an older state; this step is not there any more.").data.(Receipt)
			back.Links = c.links([]string{u.resource}, nil, now, u.i.ID, StateReverted)
			c.owe(item{kindReceipt, back})
		}
		c.mu.Unlock()
	}
}

// compareUnchecked compares the disk with the receipts after a start and after
// own records came back from a neighbour: it may be older than they say. It
// returns the resources on which nothing new may start before that.
func (c *contour) compareUnchecked() map[string]bool {
	blocked := map[string]bool{}
	var free []string
	for _, r := range slices.Sorted(maps.Keys(c.unchecked)) {
		blocked[r] = true
		if !time.Now().Before(c.unchecked[r]) && c.n.acquire([]string{r}) {
			delete(c.unchecked, r)
			free = append(free, r)
		}
	}
	if len(free) > 0 {
		c.n.wg.Go(func() {
			compared := false
			for _, r := range free {
				if c.ctx.Err() == nil && c.compareReturned(r) {
					compared = true
				}
				c.n.release([]string{r})
			}
			if compared {
				c.mu.Lock()
				c.poke()
				c.mu.Unlock()
			}
		})
	}
	return blocked
}

// serve carries out one intent as it was checked. Its resources are held until it is answered.
func (c *contour) serve(live, i *intentView, resources []string) {
	now, done := c.look(resources), c.n.o.Host.Done(c.ctx, i.Call)
	c.compare(now)
	var lost []undone
	after := now
	defer func() {
		c.revert(lost, after)
		c.n.release(resources)
		c.mu.Lock()
		delete(c.running, i.ID)
		c.poke()
		c.mu.Unlock()
	}()
	c.mu.Lock()
	defer c.mu.Unlock()
	if a := i.answer(); a.started || a.receipt != nil && a.receipt.Final() || i.recalled() || live.from != i.from {
		return
	}
	reply := func(state, text string, now map[string]string) Receipt {
		r := c.answerTo(i, state, text).data.(Receipt)
		if now != nil {
			r.Links = c.links(resources, now, now, i.ID, state)
		}
		return r
	}
	if len(c.owed) > 0 {
		return
	}
	if done == Happened {
		c.owe(item{kindReceipt, reply(StateOK, "It was already so.", now)})
		return
	}
	if done == CannotTell && c.older(i) {
		c.owe(item{kindReceipt, reply(StateUnknown, "This device lost its records and cannot tell whether the step was already done.", now)})
		return
	}
	if fresh := c.news(i, resources); fresh != nil {
		r := reply(StateNews, "Not executed: the target changed since it was last seen.", nil)
		r.Now = fresh
		c.owe(item{kindReceipt, r})
		return
	}
	if err := c.commit(item{kindStarted, started{i.ID, i.Effect, i.sum()}}); err != nil {
		c.n.o.Log("plexus: %s is not started: %v", i.ID, err)
		c.later[i.ID] = time.Now().Add(time.Second) // no busy loop
		return
	}
	caller := Caller{Contour: c.id, Node: i.By, Agent: i.Agent, Task: i.Task, Intent: i.ID}
	c.mu.Unlock()
	out := c.n.o.Host.Execute(c.ctx, caller, i.Call)
	after = c.look(resources)
	c.mu.Lock()
	lost = c.noticeOutside(now) // own records may have come back meanwhile
	r := reply(StateOK, out.Error, nil)
	switch {
	case out.Unknown:
		r.State = StateUnknown
	case out.Error != "":
		r.State = StateFailed
	}
	if r.State != StateFailed || out.Changed || !maps.Equal(now, after) {
		r.Links = c.links(resources, now, after, i.ID, r.State)
	}
	r.Result = fitResult(out.Result)
	c.owe(item{kindReceipt, r})
}

// older reports whether the work was given out before this node lost records:
// then it may have been done already.
func (c *contour) older(i *intentView) bool {
	gen := c.v.gens[c.n.id]
	if i.Gen < gen {
		return true
	}
	if i.Task == "" || c.v.task(i.Task).Gens[c.n.id] >= gen {
		return false
	}
	for _, other := range c.v.effects[effectKey(i.Owner, i.Effect)] {
		if r := other.answerOf(c.n.id).receipt; r != nil && r.State == StateAbsent && r.Gen >= gen {
			return false // somebody has already looked since then
		}
	}
	return true
}

// news returns where the resources are now if the author has not seen it.
func (c *contour) news(i *intentView, resources []string) []Base {
	seen := map[string]Base{}
	for _, b := range i.Base {
		seen[b.Resource] = b
	}
	now, stale := make([]Base, 0, len(resources)), false
	for _, r := range resources {
		at := c.v.head(c.n.id, r).base()
		b, ok := seen[r]
		// A resource without history may be touched for the first time.
		if ok && b != at || !ok && at.Rev > 0 {
			stale = true
		}
		now = append(now, at)
	}
	if !stale {
		return nil
	}
	return now
}

// settle answers an intent that was started but has no known outcome: this
// node stopped in the middle, or the world did not answer.
func (c *contour) settle(i *intentView, a answer) {
	happened, settled := false, false
	for node := range i.seen {
		happened = happened || c.can(node, RightApprove)
	}
	// After another loss the step may have been done since somebody looked:
	// the doubt gets a new number and people are asked again.
	stale := a.receipt == nil || a.receipt.Gen < c.v.gens[c.n.id]
	for node, about := range i.unseen {
		settled = settled || !stale && c.can(node, RightApprove) && about == doubt{a.receipt.Gen, a.receipt.N}
	}
	settled = settled || happened
	_, resources, err := c.plan(c.n.id, i.Call)
	if err != nil {
		resources = nil
	}
	if !settled && c.looked[i.ID] || !c.n.acquire(resources) {
		return
	}
	c.running[i.ID] = true
	c.n.wg.Go(func() {
		now, done := c.look(resources), c.n.o.Host.Done(c.ctx, i.Call)
		c.mu.Lock()
		defer c.mu.Unlock()
		defer func() {
			delete(c.running, i.ID)
			c.n.release(resources)
			c.poke()
		}()
		state := StateUnknown
		switch {
		case done == Happened || settled && happened:
			state = StateOK
		case done == NotHappened || settled:
			state = StateAbsent
		case !stale:
			c.looked[i.ID] = true
			return
		}
		text := map[string]string{StateOK: "", StateAbsent: "It did not happen.", StateUnknown: "This device stopped in the middle of the action. Check the result before repeating it."}[state]
		r := c.answerTo(i, state, text).data.(Receipt)
		r.Links = c.links(resources, nil, now, i.ID, state)
		c.owe(item{kindReceipt, r})
		c.looked[i.ID] = true
	})
}

const maxResultBytes = 128 << 10

// fitResult keeps a receipt small enough for the journal.
func fitResult(raw []byte) []byte {
	if len(raw) <= maxResultBytes {
		return raw
	}
	text, _ := encode(clip(string(raw), maxResultBytes/4))
	return fmt.Appendf(nil, `{"truncated":true,"bytes":%d,"text":%s}`, len(raw), text)
}
