// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
)

// view is the picture built from the journal. It must not depend on the order
// in which records of different feeds arrive: every rule below is a maximum
// or a union.
type view struct {
	self      NodeID
	tasks     map[string]*taskView
	intents   map[string]*intentView
	effects   map[string][]*intentView // by owner and logical step: ordered, started or answered
	open      map[string]*intentView   // addressed to this node, no final receipt
	begun     map[string]*intentView   // started by this node, no receipt yet
	chains    map[string]*chain
	gens      map[NodeID]uint64
	passports map[NodeID]stamped[Passport]
	addrs     map[NodeID]stamped[addresses]
	faults    map[NodeID]map[string]stamped[Fault] // the last word of every source
	sealed    map[NodeID]bool                      // whose records this device cannot all read
}

const (
	maxFaults = 50
	maxEpochs = 1 << 40 // takeovers of one task
	maxWord   = 512     // bytes of a name inside an order

	maxResources = 128 // of one call
)

type stamped[T any] struct {
	order string
	value T
}

// taskView keeps every word about a task in order. Whose words count is
// decided on reading, as with orders.
type taskView struct {
	Task
	known    bool
	from     string // record that introduced it
	claims   []claim
	steps    []Step
	finishes []Finish
	intents  []*intentView
	answered []*intentView // by their answers; the orders themselves may come later
}

// intentView keeps what every node said about an intent. Records can arrive
// before the intent itself, so who is entitled to speak is decided on reading.
type intentView struct {
	Intent
	known    bool
	from     string
	at       word
	answers  map[NodeID]*answer
	approved map[NodeID]approval
	recalls  map[NodeID]bool
	seen     map[NodeID]bool  // who saw that it happened
	unseen   map[NodeID]doubt // who saw that it did not, and when asked last
}

type answer struct {
	started bool
	effect  string
	sum     string
	receipt *Receipt
	order   string
	at      word
}

// answerOf is what a node said about the order, known or not.
func (i *intentView) answerOf(owner NodeID) answer {
	if a := i.answers[owner]; a != nil {
		return *a
	}
	return answer{}
}

func (i *intentView) answer() answer {
	if i.known {
		return i.answerOf(i.Owner)
	}
	return answer{}
}

func (i *intentView) said(who NodeID) *answer {
	a := i.answers[who]
	if a == nil {
		a = &answer{}
		i.answers[who] = a
	}
	return a
}

func (i *intentView) recalled() bool { return i.known && i.recalls[i.By] }

// chain is the line of receipts of one resource. head is the last receipt
// that is reached without gaps: a later one with something missing before it
// does not count as seen.
type chain struct {
	owner NodeID
	told  Link // where the owner said it is, without the links up to there
	head  Link
	ahead map[[2]uint64]change
	log   []change // the last changes up to head
}

// change is one step of a chain: who did it, or why it was noticed.
type change struct {
	Link
	intent string
	cause  string
	at     int64
}

const maxChanges = 32

func newView(self NodeID) *view {
	return &view{self: self, tasks: map[string]*taskView{}, intents: map[string]*intentView{}, effects: map[string][]*intentView{},
		open: map[string]*intentView{}, begun: map[string]*intentView{}, chains: map[string]*chain{}, gens: map[NodeID]uint64{},
		passports: map[NodeID]stamped[Passport]{}, addrs: map[NodeID]stamped[addresses]{}, faults: map[NodeID]map[string]stamped[Fault]{},
		sealed: map[NodeID]bool{}}
}

func chainKey(owner NodeID, resource string) string { return string(owner) + "\n" + resource }

func effectKey(owner NodeID, effect string) string { return string(owner) + "\n" + effect }

func genLink(resource string, gen uint64) Link {
	return Link{Resource: resource, Gen: gen, Hash: fmt.Sprintf("gen:%d", gen)}
}

func linkHash(l Link, intent, state string) string {
	return sumOf(fmt.Appendf(nil, "%s\n%d\n%d\n%s\n%s\n%s\n%s", l.Resource, l.Gen, l.Rev, l.Prev, l.Digest, intent, state))
}

func (v *view) task(id string) *taskView {
	t := v.tasks[id]
	if t == nil {
		t = &taskView{Task: Task{ID: id}}
		v.tasks[id] = t
	}
	return t
}

func (v *view) intent(id string) *intentView {
	i := v.intents[id]
	if i == nil {
		i = &intentView{Intent: Intent{ID: id}, answers: map[NodeID]*answer{}, approved: map[NodeID]approval{}, recalls: map[NodeID]bool{}, seen: map[NodeID]bool{}, unseen: map[NodeID]doubt{}}
		v.intents[id] = i
	}
	return i
}

func (v *view) chain(owner NodeID, resource string) *chain {
	key := chainKey(owner, resource)
	c := v.chains[key]
	if c == nil {
		c = &chain{owner: owner, head: genLink(resource, v.gens[owner]), ahead: map[[2]uint64]change{}}
		v.chains[key] = c
	}
	return c
}

func (c *chain) extend(gen uint64, sealed bool) {
	if gen > c.head.Gen {
		c.head = genLink(c.head.Resource, gen)
	}
	for {
		next, ok := c.ahead[[2]uint64{c.head.Gen, c.head.Rev + 1}]
		if !ok || next.Prev != c.head.Hash {
			if !sealed {
				break
			}
			if next, ok = c.beyond(); !ok {
				break
			}
		}
		c.head = next.Link
		c.log = insert(c.log, next, compareChanges)
	}
	for at, old := range c.ahead {
		if at[0] < c.head.Gen || at[0] == c.head.Gen && at[1] <= c.head.Rev {
			delete(c.ahead, at)
			c.log = insert(c.log, old, compareChanges) // whichever feed was read first
		}
	}
	c.log = c.log[max(0, len(c.log)-maxChanges):]
}

func compareChanges(a, b change) int {
	return cmp.Or(cmp.Compare(a.Gen, b.Gen), cmp.Compare(a.Rev, b.Rev))
}

// beyond is the last known link after a gap. A device that cannot read all
// records of the owner may never close it: for it his last word counts.
func (c *chain) beyond() (change, bool) {
	last := change{Link: c.told}
	for _, l := range c.ahead {
		if l.base().after(last.base()) {
			last = l
		}
	}
	return last, last.base().after(c.head.base())
}

func (v *view) link(owner NodeID, links []Link, intent, cause string, at int64) {
	for _, l := range links {
		c := v.chain(owner, l.Resource)
		c.ahead[[2]uint64{l.Gen, l.Rev}] = change{l, intent, cause, at}
		c.extend(v.gens[owner], v.sealed[owner])
	}
}

// seal notes that this device cannot read some records of an owner.
func (v *view) seal(owner NodeID) {
	if v.sealed[owner] {
		return
	}
	v.sealed[owner] = true
	for _, c := range v.chains {
		if c.owner == owner {
			c.extend(v.gens[owner], true)
		}
	}
}

// head is the last receipt of a resource this node has seen without gaps.
func (v *view) head(owner NodeID, resource string) Link {
	if c := v.chains[chainKey(owner, resource)]; c != nil {
		return c.head
	}
	return genLink(resource, v.gens[owner])
}

// later reports whether receipt b (from record order) outranks a.
func later(a *Receipt, aOrder string, b *Receipt, bOrder string) bool {
	return a == nil || cmp.Or(cmp.Compare(b.Gen, a.Gen), cmp.Compare(b.N, a.N), cmp.Compare(bOrder, aOrder)) > 0
}

// apply projects one record. Unknown kinds stay in the journal untouched.
func (v *view) apply(h header, b body) error {
	order := h.place()
	at := word{h.Author, h.Epoch, h.Launch, h.Seq, order}
	switch b.Kind {
	case kindTask:
		return decode(b, func(t Task) {
			if t.ID != ownedID("t", h.Author, t.Nonce) {
				return
			}
			if view := v.task(t.ID); !view.known || order < view.from {
				t.By = h.Author
				view.Task, view.known, view.from = t, true, order
			}
		})
	case kindClaim:
		return decode(b, func(c claim) {
			if c.Epoch > maxEpochs {
				return // the next one could not be counted
			}
			if c.word = at; !c.Free {
				c.Holder = h.Author
			}
			t := v.task(c.Task)
			t.claims = insert(t.claims, c, compareClaims)
		})
	case kindStep:
		return decode(b, func(s Step) {
			s.By, s.word = h.Author, at
			t := v.task(s.Task)
			t.steps = insert(t.steps, s, compareSteps)
		})
	case kindFinish:
		return decode(b, func(f Finish) {
			if f.State != TaskDone && f.State != TaskFailed && f.State != TaskCancelled {
				return
			}
			f.By, f.word = h.Author, at
			t := v.task(f.Task)
			t.finishes = insert(t.finishes, f, compareFinish)
		})
	case kindIntent:
		return decode(b, func(in Intent) {
			if in.ID != ownedID("i", h.Author, in.Nonce) || in.Effect == "" || !in.fits() {
				return
			}
			i := v.intent(in.ID)
			if i.known && order >= i.from {
				return
			}
			if i.known {
				v.forget(i)
			}
			in.By = h.Author
			i.Intent, i.known, i.from, i.at = in, true, order, at
			v.index(in.Owner, in.Effect, i)
			if in.Task != "" {
				t := v.task(in.Task)
				t.intents = append(t.intents, i)
			}
			v.refresh(i)
		})
	case kindStarted:
		return decode(b, func(s started) {
			i := v.intent(s.Intent)
			a := i.said(h.Author)
			a.started, a.effect, a.sum = true, s.Effect, s.Sum
			v.index(h.Author, s.Effect, i)
			v.refresh(i)
		})
	case kindReceipt:
		return decode(b, func(r Receipt) {
			i := v.intent(r.Intent)
			v.link(h.Author, r.Links, r.Intent, r.State, h.At)
			for _, b := range r.Now {
				if c := v.chain(h.Author, b.Resource); b.after(c.told.base()) {
					c.told = Link{Resource: b.Resource, Gen: b.Gen, Rev: b.Rev, Hash: b.Hash}
					c.extend(v.gens[h.Author], v.sealed[h.Author])
				}
			}
			if a := i.said(h.Author); later(a.receipt, a.order, &r, order) {
				a.receipt, a.order, a.at, a.effect, a.sum = &r, order, at, r.Effect, r.Sum
			}
			if r.Task != "" {
				if t := v.task(r.Task); !slices.Contains(t.answered, i) {
					t.answered = append(t.answered, i)
				}
			}
			v.index(h.Author, r.Effect, i)
			v.refresh(i)
		})
	case kindObserved:
		return decode(b, func(o observed) { v.link(h.Author, o.Links, "", o.Cause, h.At) })
	case kindGen:
		return decode(b, func(g generation) {
			if g.Gen <= v.gens[h.Author] {
				return
			}
			v.gens[h.Author] = g.Gen
			for _, c := range v.chains {
				if c.owner == h.Author {
					c.extend(g.Gen, v.sealed[h.Author])
				}
			}
		})
	case kindApproval:
		return decode(b, func(a approval) {
			i := v.intent(a.Intent)
			old, ok := i.approved[h.Author]
			if !ok || old.Allow && !a.Allow || old.Allow == a.Allow && a.Sum > old.Sum { // a refusal is final
				i.approved[h.Author] = a
			}
		})
	case kindRecall:
		return decode(b, func(r recall) {
			i := v.intent(r.Intent)
			i.recalls[h.Author] = true
			v.refresh(i)
		})
	case kindVerdict:
		return decode(b, func(d verdict) {
			i := v.intent(d.Intent)
			if last := i.unseen[h.Author]; d.Happened {
				i.seen[h.Author] = true
			} else if cmp.Or(cmp.Compare(d.Gen, last.Gen), cmp.Compare(d.N, last.N)) > 0 {
				i.unseen[h.Author] = d.doubt
			}
			v.refresh(i)
		})
	case kindFault:
		return decode(b, func(f Fault) {
			f.Node = h.Author
			if v.faults[h.Author] == nil {
				v.faults[h.Author] = map[string]stamped[Fault]{}
			}
			if v.faults[h.Author][f.Source].order < order {
				v.faults[h.Author][f.Source] = stamped[Fault]{order, f}
			}
		})
	case kindPassport:
		return decode(b, func(p Passport) {
			if v.passports[h.Author].order < order {
				v.passports[h.Author] = stamped[Passport]{order, p}
			}
		})
	case kindAddresses:
		return decode(b, func(a addresses) {
			if a.List = cleanAddresses(a.List); v.addrs[h.Author].order < order {
				v.addrs[h.Author] = stamped[addresses]{order, a}
			}
		})
	}
	return nil
}

func decode[T any](b body, use func(T)) error {
	var value T
	if err := json.Unmarshal(b.Data, &value); err != nil {
		return fmt.Errorf("plexus: %s record: %w", b.Kind, err)
	}
	use(value)
	return nil
}

// insert keeps a list sorted; every record has its own place in it.
func insert[T any](list []T, x T, compare func(a, b T) int) []T {
	at, found := slices.BinarySearchFunc(list, x, compare)
	if found {
		return list
	}
	return slices.Insert(list, at, x)
}

// The highest epoch counts, then the highest node id.
func compareClaims(a, b claim) int {
	return cmp.Or(cmp.Compare(a.Epoch, b.Epoch), cmp.Compare(a.Holder, b.Holder), cmp.Compare(a.To, b.To), cmp.Compare(a.order, b.order))
}

func compareSteps(a, b Step) int {
	return cmp.Or(cmp.Compare(a.Epoch, b.Epoch), cmp.Compare(a.N, b.N), cmp.Compare(a.order, b.order))
}

func compareFinish(a, b Finish) int {
	return cmp.Or(cmp.Compare(a.Epoch, b.Epoch), cmp.Compare(a.By, b.By), cmp.Compare(a.order, b.order))
}

// faultsOf lists what is wrong on a device now, newest first.
func (v *view) faultsOf(id NodeID) []Fault {
	out := []Fault{}
	for _, f := range v.faults[id] {
		if f.value.Text != "" {
			out = append(out, f.value)
		}
	}
	slices.SortFunc(out, func(a, b Fault) int { return compareInts(b.At, a.At, a.ID, b.ID) })
	return out[:min(len(out), maxFaults)]
}

func (v *view) index(owner NodeID, effect string, i *intentView) {
	key := effectKey(owner, effect)
	if !slices.Contains(v.effects[key], i) {
		v.effects[key] = append(v.effects[key], i)
	}
}

// forget removes an intent from the indexes before another record replaces it.
func (v *view) forget(i *intentView) {
	drop := func(list []*intentView) []*intentView {
		return slices.DeleteFunc(slices.Clone(list), func(x *intentView) bool { return x == i })
	}
	key := effectKey(i.Owner, i.Effect)
	v.effects[key] = drop(v.effects[key])
	if t := v.tasks[i.Task]; t != nil {
		t.intents = drop(t.intents)
	}
	delete(v.open, i.ID)
}

// refresh keeps the list of work waiting for this node.
func (v *view) refresh(i *intentView) {
	if mine := i.answerOf(v.self); mine.started && mine.receipt == nil {
		v.begun[i.ID] = i
	} else {
		delete(v.begun, i.ID)
	}
	if !i.known || i.Owner != v.self {
		return
	}
	if a := i.answer(); a.receipt != nil && a.receipt.Final() || i.withdrawn() {
		delete(v.open, i.ID)
		return
	}
	v.open[i.ID] = i
}

// withdrawn reports whether an order was taken back before it began. One that
// waits for a confirmation has not begun.
func (i *intentView) withdrawn() bool {
	a := i.answer()
	return i.recalled() && !a.started && (a.receipt == nil || a.receipt.State == StateApproval)
}

// state is what the intent looks like from outside.
func (i *intentView) state() string {
	if i.withdrawn() {
		return StateRecalled
	}
	if a := i.answer(); a.receipt != nil {
		return a.receipt.State
	}
	return StateOpen
}

// fits reports whether the names in an order are short enough for its answer.
func (in Intent) fits() bool {
	return max(len(in.Effect), len(in.Task), len(in.Agent), len(in.Call.Tool)) <= maxWord
}

// sum identifies exactly what an intent asks for.
func (in Intent) sum() string {
	raw, _ := json.Marshal(struct {
		Owner NodeID
		Call  Call
	}{in.Owner, in.Call})
	return sumOf(raw)
}
