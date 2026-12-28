// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/quardexus/dexus/internal/ownfile"
)

// contour is this node's copy of one group.
type contour struct {
	n   *Node
	id  string
	dir string
	ctx context.Context
	end context.CancelFunc

	mu     sync.Mutex
	m      *members
	keys   map[uint32][]byte
	spare  [][]byte        // keys of a book that was given up
	shared map[string]bool // which of them everyone has
	j      *journal
	v      *view
	own    feedID
	starts uint64                // the latest start of this device before this one
	locked map[uint32][]lockedAt // records whose key has not arrived yet
	mark   mark
	closed bool
	accept bool // let the members act on this node
	born   time.Time

	running   map[string]bool      // intents being served
	runs      map[string]*Run      // tasks carried by this node
	waiting   map[string]time.Time // since when a task has no live holder, or an order no task
	owed      []item               // receipts the disk refused so far
	unpaid    string               // why
	later     map[string]time.Time // orders that wait a little before the next try
	restored  bool                 // my own records came back from a neighbour
	returned  time.Time            // when they last did
	unchecked map[string]time.Time // resources not compared with the receipts since then, and when to try
	sightings map[string]*sighting // what each conversation saw last
	unsaved   bool                 // they are newer than their file
	saved     time.Time
	needs     map[string][]string         // resources a refused call turned out to touch
	looked    map[string]bool             // unknown outcomes already compared with the disk
	offers    map[*link]map[feedID]uint64 // what each neighbour has
	asked     map[feedID]*link            // records on their way to this node
	asking    map[*link]*request
	met       map[NodeID]bool // members that told what they have since this start
	inquired  map[NodeID]bool // members being asked for it
	greeted   time.Time       // when the neighbours last heard where this device is
	changed   chan struct{}   // closed and replaced on every change
	wake      chan struct{}
}

// mark is how much this device once had, kept apart from the journal: a folder
// brought back from an old copy has less.
type mark struct {
	Feeds  map[string]uint64 `json:"feeds"`           // length of my own feeds, by launch
	Starts uint64            `json:"starts"`          // how often I started
	Gen    uint64            `json:"gen"`             // my last generation
	Book   uint64            `json:"book"`            // entries of the membership
	Given  map[string]uint64 `json:"given,omitempty"` // lost records a person gave up
	Told   uint64            `json:"told,omitempty"`  // the entry of my book that a neighbour has too
}

// request is what a neighbour was asked for.
type request struct {
	at   time.Time
	have map[feedID]uint64 // how long each feed was then
}

type lockedAt struct {
	feed feedID
	seq  uint64
}

type item struct {
	kind string
	data any
}

// contourState is the small mutable file next to the journal.
type contourState struct {
	Book   []signed          `json:"book"`
	Keys   map[uint32][]byte `json:"keys"` // sealed by the host
	Spare  [][]byte          `json:"spare,omitempty"`
	Accept bool              `json:"accept"`
}

var errNotItsFolder = errors.New("plexus: the folder belongs to another contour")

func (n *Node) openContour(id string) (*contour, error) {
	dir := filepath.Join(n.o.Dir, id)
	raw, err := os.ReadFile(filepath.Join(dir, "contour.json"))
	if err != nil {
		return nil, err
	}
	var state contourState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("plexus: contour %s is unreadable: %w", id, err)
	}
	m, err := readBook(state.Book)
	if err != nil {
		return nil, fmt.Errorf("plexus: contour %s is unreadable: %w", id, err)
	}
	if m.ID != id {
		return nil, errNotItsFolder // a copy somebody made next to the original
	}
	keys, spare := map[uint32][]byte{}, make([][]byte, len(state.Spare))
	for epoch, sealed := range state.Keys {
		if keys[epoch], err = n.o.Reveal(sealed); err != nil {
			return nil, fmt.Errorf("plexus: contour key %d: %w", epoch, err)
		}
	}
	for k, sealed := range state.Spare {
		if spare[k], err = n.o.Reveal(sealed); err != nil {
			return nil, fmt.Errorf("plexus: a former contour key: %w", err)
		}
	}
	return n.startContour(m, keys, spare, state.Accept)
}

func (n *Node) startContour(m *members, keys map[uint32][]byte, spare [][]byte, accept bool) (*contour, error) {
	c := &contour{n: n, id: m.ID, dir: filepath.Join(n.o.Dir, m.ID), m: m, keys: keys, spare: spare, shared: map[string]bool{}, v: newView(n.id), accept: accept, born: time.Now(),
		own: feedID{n.id, randomID("l")}, locked: map[uint32][]lockedAt{}, running: map[string]bool{},
		runs: map[string]*Run{}, waiting: map[string]time.Time{}, later: map[string]time.Time{}, needs: map[string][]string{}, looked: map[string]bool{},
		offers: map[*link]map[feedID]uint64{}, asked: map[feedID]*link{}, asking: map[*link]*request{}, met: map[NodeID]bool{}, inquired: map[NodeID]bool{}, greeted: time.Now(), saved: time.Now(),
		changed: make(chan struct{}), wake: make(chan struct{}, 1), restored: true, returned: time.Now(), unchecked: map[string]time.Time{}}
	c.ctx, c.end = context.WithCancel(n.ctx)
	if err := c.save(); err != nil {
		return nil, err
	}
	c.loadSightings()
	c.mark = n.loadMark(c.id)
	c.starts = c.mark.Starts
	j, err := openJournal(filepath.Join(c.dir, "feeds"), c.id, n.o.Log, func(h header, r record) {
		c.project(h, r)
	})
	if err != nil {
		return nil, err
	}
	c.j = j
	j.fail = n.o.fail
	if len(c.spare) > len(spare) { // they came with a record that could be read later than those they open
		c.reopen(func(uint32) bool { return true })
	}
	for _, launch := range c.ownLaunches() {
		c.mark.Feeds[launch] = max(c.mark.Feeds[launch], j.length(feedID{n.id, launch}))
	}
	c.mark.Book = max(c.mark.Book, m.Rev)
	n.wg.Go(c.loop)
	return c, nil
}

func (c *contour) save() error {
	state := contourState{Book: c.m.book, Keys: map[uint32][]byte{}, Accept: c.accept}
	for epoch, key := range c.keys {
		sealed, err := c.n.o.Protect(key)
		if err != nil {
			return err
		}
		state.Keys[epoch] = sealed
	}
	for _, key := range c.spare {
		sealed, err := c.n.o.Protect(key)
		if err != nil {
			return err
		}
		state.Spare = append(state.Spare, sealed)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	return ownfile.Write(filepath.Join(c.dir, "contour.json"), raw)
}

// project decrypts a stored record and adds it to the picture.
func (c *contour) project(h header, r record) {
	if h.Author == c.n.id && h.Launch != c.own.Launch {
		c.starts = max(c.starts, h.Start)
	}
	b, err := body{}, errNoKey
	for _, key := range append([][]byte{c.keys[h.Epoch]}, c.spare...) {
		if err != nil && key != nil {
			b, err = r.open(h, key)
		}
	}
	if err != nil {
		if c.keys[h.Epoch] != nil {
			c.n.o.Log("plexus: record %s/%d cannot be opened: %v", h.Author.Short(), h.Seq, err)
		}
		c.locked[h.Epoch] = append(c.locked[h.Epoch], lockedAt{h.feed(), h.Seq})
		c.v.seal(h.Author)
		return
	}
	if b.Kind == kindKeys {
		c.learnKeys(b)
		return
	}
	if err := c.v.apply(h, b); err != nil {
		c.n.o.Log("plexus: record %s/%d is ignored: %v", h.Author.Short(), h.Seq, err)
	}
}

// reopen adds the records that waited for a key.
func (c *contour) reopen(which func(epoch uint32) bool) {
	for _, epoch := range slices.Sorted(maps.Keys(c.locked)) {
		if !which(epoch) {
			continue
		}
		waiting := c.locked[epoch]
		delete(c.locked, epoch)
		for _, at := range waiting {
			records, err := c.j.read(at.feed, at.seq, at.seq, 1)
			if err != nil || len(records) != 1 {
				c.locked[epoch] = append(c.locked[epoch], at)
				continue
			}
			if h, err := records[0].check(c.id); err == nil {
				c.project(h, records[0])
			}
		}
	}
	clear(c.v.sealed)
	for _, list := range c.locked {
		for _, at := range list {
			c.v.sealed[at.feed.Author] = true
		}
	}
}

const maxSpareKeys = 64

// learnKeys takes keys of a list of devices that somebody gave up.
func (c *contour) learnKeys(b body) {
	fresh := false
	_ = decode(b, func(f formerKeys) {
		for _, key := range f.Keys {
			c.shared[string(key)] = true
			if len(key) == keySize && len(c.spare) < maxSpareKeys && !slices.ContainsFunc(c.spare, func(have []byte) bool { return bytes.Equal(have, key) }) {
				c.spare, fresh = append(slices.Clip(c.spare), key), true
			}
		}
	})
	if !fresh || c.j == nil {
		return
	}
	if err := c.save(); err != nil {
		c.n.o.Log("plexus: former keys are not saved: %v", err) // they are in the journal too
	}
	c.reopen(func(uint32) bool { return true })
}

// shareKeys gives everyone the keys of a list this device gave up.
func (c *contour) shareKeys() {
	var f formerKeys
	for _, key := range c.spare {
		if !c.shared[string(key)] {
			f.Keys = append(f.Keys, key)
		}
	}
	if len(f.Keys) > 0 && c.keys[c.m.Epoch] != nil && !c.expelledSelf() && c.behind() == 0 {
		if err := c.commit(item{kindKeys, f}); err != nil {
			c.n.o.Log("plexus: former keys are not shared: %v", err)
		}
	}
}

func (c *contour) ownLaunches() []string {
	var out []string
	for id := range c.j.feeds {
		if id.Author == c.n.id {
			out = append(out, id.Launch)
		}
	}
	return out
}

// behind counts what this device once had and lost: by its own mark, which the
// others raise when they show records it signed and does not have.
func (c *contour) behind() uint64 {
	lost := max(c.mark.Book, c.m.Rev) - c.m.Rev
	for launch, n := range c.mark.Feeds {
		lost += n - min(n, c.j.length(feedID{c.n.id, launch}))
	}
	return lost
}

// lost reports whether a record of this device is unknown to it and was not
// given up.
func (c *contour) lost(launch string, seq uint64) bool {
	return seq > max(c.j.length(feedID{c.n.id, launch}), c.mark.Given[launch])
}

// renew starts a new generation of this node: what it did before and does not
// remember is lost for good.
func (c *contour) renew() error {
	gen := max(c.v.gens[c.n.id]+1, c.mark.Gen+1, uint64(time.Now().Unix()))
	if err := c.commit(item{kindGen, generation{gen}}); err != nil {
		return err
	}
	c.mark.Gen = gen
	for launch := range c.mark.Feeds {
		c.mark.Feeds[launch] = c.j.length(feedID{c.n.id, launch})
	}
	c.mark.Book = c.m.Rev
	c.n.saveMark(c.id, c.mark)
	return nil
}

// fault lets the whole contour see an error of this node.
func (c *contour) fault(source, text string) {
	if c.v.faults[c.n.id][source].value.Text == text {
		return
	}
	if err := c.commit(item{kindFault, Fault{ID: randomID("f"), Source: source, Text: text, At: time.Now().UnixMilli()}}); err != nil {
		c.n.o.Log("plexus: fault %s: %s: %v", source, text, err)
	}
}

var errClosed = errors.New("plexus: this device is closing")

var errNoKey = errors.New("plexus: this node may not read the contour")

// commit writes a record of this node. It returns after it is on the disk; one
// that did not get there is taken back, or it would be sent all the same.
func (c *contour) commit(it item) error {
	if c.closed {
		return errClosed
	}
	key, ok := c.keys[c.m.Epoch]
	if !ok {
		return errNoKey
	}
	if _, ok := c.m.Active[c.n.id]; !ok {
		return errors.New("plexus: this node is not a member any more")
	}
	h := header{V: 1, Contour: c.id, Author: c.n.id, Launch: c.own.Launch, Seq: c.j.length(c.own) + 1, Prev: c.j.last(c.own),
		Start: c.starts + 1, Epoch: c.m.Epoch, At: time.Now().UnixMilli()}
	r, err := newRecord(c.n.o.Signer, h, key, it.kind, it.data)
	if err != nil {
		return err
	}
	var before *feed
	if f := c.j.feeds[c.own]; f != nil {
		copied := *f
		before = &copied
	}
	if err := c.j.append(h, r); err != nil {
		return err
	}
	if err := c.j.sync(c.j.feeds[c.own]); err != nil {
		return errors.Join(err, c.j.undo(c.own, before))
	}
	c.project(h, r)
	c.mark.Feeds[c.own.Launch], c.mark.Starts = c.j.length(c.own), c.starts+1
	c.n.saveMark(c.id, c.mark)
	c.touch()
	c.n.announce(c, c.own)
	return nil
}

// touch tells everyone who waits that the picture changed.
func (c *contour) touch() {
	close(c.changed)
	c.changed = make(chan struct{})
	c.poke()
	c.n.notify(c.id)
}

func (c *contour) poke() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *contour) loop() {
	c.mu.Lock()
	c.wellAgain()
	c.mu.Unlock()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.wake:
		case <-tick.C:
		}
		c.mu.Lock()
		c.upkeep()
		if c.pay() {
			c.serveOwn()
			c.carry()
		}
		c.mu.Unlock()
	}
}

const sightingsEvery = 10 * time.Second

// upkeep repeats what may have got lost: a greeting brings back a missed
// record or membership change, and a neighbour that stays silent is not
// waited for.
func (c *contour) upkeep() {
	silent := false
	for l, r := range c.asking {
		if time.Since(r.at) > c.n.o.Patience {
			c.answered(l, true, nil)
			silent = true
		}
	}
	if silent {
		c.pull()
	}
	if time.Since(c.greeted) >= c.n.o.Patience {
		c.greetAll()
		c.shareKeys()
	}
	if c.unsaved && time.Since(c.saved) >= sightingsEvery {
		c.saveSightings()
	}
	if c.early() {
		c.inquire()
	}
}

// pay writes receipts the disk refused earlier. Until they are safe this node
// starts nothing new.
func (c *contour) pay() bool {
	for len(c.owed) > 0 {
		if err := c.commit(c.relink(c.owed[0])); err != nil {
			if c.unpaid != err.Error() {
				c.unpaid = err.Error()
				c.n.o.Log("plexus: an answer cannot be written down, nothing new is started: %v", err)
			}
			return false
		}
		c.owed, c.unpaid = c.owed[1:], ""
	}
	return true
}

// relink puts the links of an answer behind the last ones: another answer may
// have waited for the disk before it.
func (c *contour) relink(it item) item {
	follow := func(links []Link, intent, state string) []Link {
		out := make([]Link, 0, len(links))
		for _, l := range links {
			out = append(out, c.v.head(c.n.id, l.Resource).next(l.Digest, intent, state))
		}
		return out
	}
	switch data := it.data.(type) {
	case Receipt:
		data.Links = follow(data.Links, data.Intent, data.State)
		it.data = data
	case observed:
		data.Links = follow(data.Links, "", data.Cause)
		it.data = data
	}
	return it
}

// owe writes an answer down now, or as soon as the disk takes it. One that
// fits into no record would block everything after it, so it is cut.
func (c *contour) owe(it item) {
	if r, ok := it.data.(Receipt); ok {
		if _, err := encodeBody(it.kind, r); err != nil {
			r.Result, r.Error = nil, "The answer does not fit into a record."
			it.data = r
		}
		if r.Final() {
			delete(c.waiting, r.Intent)
		}
	}
	if len(c.owed) > 0 || c.commit(it) != nil {
		c.owed = append(c.owed, it)
	}
}

func (c *contour) can(id NodeID, right string) bool {
	member, ok := c.m.Active[id]
	return ok && member.Can(right)
}

// receive stores records of one feed that a neighbour sent.
func (c *contour) receive(id feedID, records []record) (stored int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var failed error
	if id.Author != c.n.id && c.j.full(id.Author, c.n.o.quota) {
		c.fault("records", fmt.Sprintf("The records of %q take up too much space here. Newer ones are not taken any more.", c.m.Active[id.Author].Name))
		return 0, fmt.Errorf("plexus: the records of %s take up too much space", id.Author.Short())
	}
	for _, r := range records {
		h, err := r.check(c.id)
		if err == nil && h.feed() != id {
			err = errors.New("plexus: a record of another feed")
		}
		if err == nil && !c.m.accepts(h.Author, h.Launch, h.Seq) {
			err = fmt.Errorf("plexus: %s may not write here", h.Author.Short())
		}
		if err == nil && !c.m.could(h.Author, RightRead, h.Epoch) { // nor has it the key
			err = fmt.Errorf("plexus: %s could not read the contour when it wrote this", h.Author.Short())
		}
		if err == nil && h.Seq <= c.j.length(id) {
			continue
		}
		if err == nil {
			err = c.j.append(h, r)
		}
		if err != nil {
			failed = err
			break
		}
		if id.Author == c.n.id {
			c.restored, c.returned = true, time.Now()
		}
		stored++
		c.project(h, r)
	}
	if stored == 0 {
		return 0, failed
	}
	if err := c.j.flush(); err != nil {
		return 0, err
	}
	c.touch()
	return stored, failed
}

// learn takes over membership entries of a neighbour that follow the known
// ones. When the books parted, answer is what it needs to hear.
func (c *contour) learn(from NodeID, docs []signed) (changed bool, answer *message, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	whole := &message{T: "ask", Contour: c.id}
	if len(docs) > 0 {
		if e, err := parseEntry(docs[0]); err == nil && e.Rev == 1 {
			return c.compareBook(from, docs)
		}
	}
	next := c.m.clone()
	for _, doc := range docs {
		var e entry
		if e, err = parseEntry(doc); err != nil {
			break
		}
		if e.Rev <= next.Rev {
			if next.book[e.Rev-1].hash() != doc.hash() {
				return false, whole, nil
			}
			continue
		}
		if e.Rev == next.Rev+1 && e.Prev != next.Head {
			return false, whole, nil
		}
		if err = next.apply(doc); err != nil {
			break
		}
	}
	if next.Rev == c.m.Rev {
		return false, nil, err
	}
	if failed := c.turn(next, len(c.m.book)); failed != nil {
		return false, nil, failed
	}
	return true, nil, err
}

// compareBook holds a whole book against mine.
func (c *contour) compareBook(from NodeID, docs []signed) (changed bool, answer *message, err error) {
	if docs[0].hash() != c.id { // before the signatures of a long book are checked
		return false, nil, errors.New("plexus: a book of another contour")
	}
	other, err := readBook(docs)
	if err != nil {
		return false, nil, err
	}
	shared, split := parted(c.m, other)
	switch {
	case !split && other.Rev <= c.m.Rev:
		return false, nil, nil
	case !split:
		return true, nil, c.turn(other, shared)
	case c.m.outranks(other, shared):
		if docs := c.bookFor(from, 0); len(docs) > 0 {
			answer = &message{T: "book", Contour: c.id, Docs: docs}
		}
		return false, answer, nil
	case !other.outranks(c.m, shared):
		if _, member := c.m.Active[from]; member { // anybody else may have made it up
			text := "The list of devices went two ways and cannot be joined. Leave the contour on this device and join it again."
			if c.m.Keeper == c.n.id {
				text = fmt.Sprintf("%s follows another list of devices. It has to leave the contour and join it again.", c.m.Active[from].Name)
			}
			c.fault("membership", text)
		}
		return false, nil, nil
	}
	mine := c.m.Keeper == c.n.id && other.Keeper == c.n.id
	if err := c.turn(other, shared); err != nil {
		return false, nil, err
	}
	if mine {
		c.fault("restored", "This device was restored from an old copy and had changed the list of devices there. Those changes are undone: check the list.")
	}
	return true, nil, nil
}

// turn makes another book the current one. It shares the first entries with
// the present one; keys of the entries given up still open what was written.
func (c *contour) turn(next *members, shared int) error {
	kept, _ := parseEntry(c.m.book[shared-1])
	keys, spare := map[uint32][]byte{}, slices.Clone(c.spare)
	for epoch, key := range c.keys {
		if epoch <= kept.Epoch {
			keys[epoch] = key
		} else {
			spare = append(spare, key)
		}
	}
	for _, doc := range next.book[shared:] {
		e, _ := parseEntry(doc)
		for epoch, key := range c.n.keysFor(next.ID, e) {
			if keys[epoch] == nil {
				keys[epoch] = key
			}
		}
	}
	return c.become(next, keys, spare)
}

// become puts a book in force once it is on the disk.
func (c *contour) become(next *members, keys map[uint32][]byte, spare [][]byte) error {
	old, oldKeys, oldSpare := c.m, c.keys, c.spare
	c.m, c.keys, c.spare = next, keys, spare
	if err := c.save(); err != nil {
		c.m, c.keys, c.spare = old, oldKeys, oldSpare
		return err
	}
	c.mark.Book = max(c.mark.Book, next.Rev)
	c.n.saveMark(c.id, c.mark)
	c.reopen(func(epoch uint32) bool { return keys[epoch] != nil && !bytes.Equal(keys[epoch], oldKeys[epoch]) })
	c.shareKeys()
	c.wellAgain()
	c.touch()
	return nil
}

// wellAgain takes back what a new list or a new start may have mended. If not, it
// is reported again.
func (c *contour) wellAgain() {
	if c.keys[c.m.Epoch] == nil || c.expelledSelf() || c.behind() > 0 {
		return
	}
	for _, source := range []string{"journal", "membership", "records"} {
		c.fault(source, "")
	}
}

// amend writes the next membership entry; only the keeper can.
func (c *contour) amend(op string, fill func(*entry, *members) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m.Keeper != c.n.id {
		return fmt.Errorf("plexus: only %s changes the membership", c.m.Active[c.m.Keeper].Name)
	}
	if c.behind() > 0 {
		return errors.New("plexus: this device first waits for the records it lost: the list of devices may be newer than its own")
	}
	e := c.m.draft(c.n.id, op)
	if err := fill(&e, c.m); err != nil {
		return err
	}
	keys := maps.Clone(c.keys)
	if op == "admit" || op == "expel" {
		to := maps.Clone(c.m.Active)
		if op == "admit" {
			to[e.Member.ID] = *e.Member
		} else {
			delete(to, e.Member.ID)
		}
		maps.DeleteFunc(to, func(_ NodeID, m Member) bool { return !m.Can(RightRead) })
		key, err := e.rekey(c.id, to)
		if err != nil {
			return err
		}
		keys[e.Epoch] = key
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	doc, err := signRaw(c.n.o.Signer, membersContext, raw)
	if err != nil {
		return err
	}
	next := c.m.clone()
	if err := next.apply(doc); err != nil {
		return err
	}
	if err := c.become(next, keys, c.spare); err != nil {
		return err
	}
	c.fault("restored", "") // a person has looked at the list
	c.n.spread(c)
	return nil
}

// admit adds or changes a member. history seals the earlier keys to it too.
func (c *contour) admit(member Member, history bool) error {
	return c.amend("admit", func(e *entry, m *members) error {
		e.Member = &member
		if len(m.past[member.ID]) > 0 {
			e.Cut = c.cut(member.ID)
		}
		if !history || !member.Can(RightRead) {
			return nil
		}
		e.Past = map[uint32][]byte{}
		for epoch, key := range c.keys {
			sealed, err := sealTo(member.Box, key, keyContext(c.id, epoch, member.ID))
			if err != nil {
				return err
			}
			e.Past[epoch] = sealed
		}
		return nil
	})
}

func (c *contour) expel(id NodeID) error {
	return c.amend("expel", func(e *entry, m *members) error {
		e.Member, e.Cut = &Member{ID: id}, c.cut(id)
		return nil
	})
}

// cut is how far this device knows the feeds of another one.
func (c *contour) cut(id NodeID) map[string]uint64 {
	cut := map[string]uint64{"": 0} // never empty: earlier versions name none
	for feed, n := range c.j.heads() {
		if feed.Author == id {
			cut[feed.Launch] = n
		}
	}
	return cut
}
