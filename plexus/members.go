// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Rights a member can hold.
const (
	RightCommand = "command" // ask other nodes to act
	RightExecute = "execute" // act when asked
	RightCompute = "compute" // answer model requests
	RightApprove = "approve" // confirm dangerous actions
	RightRead    = "read"    // read the journal; without it a node only carries it sealed
)

// AllRights is what an owner's own device gets.
var AllRights = []string{RightCommand, RightExecute, RightCompute, RightApprove, RightRead}

// Link policies of a contour.
const (
	LinksManual = "manual" // only the connections people set up; a lost one is retried, nothing else
	LinksSticky = "sticky" // members share their addresses and connect to each other in every way they can
)

const (
	membersContext = "plexus.members.v1"
	maxMembers     = 256
	maxNameBytes   = 128
)

// Member is one node of a contour.
type Member struct {
	ID     NodeID   `json:"id"`
	Name   string   `json:"name"`
	Box    []byte   `json:"box"` // X25519 key contour keys are sealed to
	Rights []string `json:"rights"`
}

// Can reports whether the member holds a right.
func (m Member) Can(right string) bool { return slices.Contains(m.Rights, right) }

// entry is one step of the membership book. The book is a resource like any
// other: only its keeper writes it, so there is never a second next version.
type entry struct {
	V       int               `json:"v"`
	Contour string            `json:"contour,omitempty"` // empty in the first entry: its hash is the contour id
	Rev     uint64            `json:"rev"`
	Prev    string            `json:"prev,omitempty"`
	Op      string            `json:"op"` // found, admit, expel, policy, keeper
	By      NodeID            `json:"by"`
	At      int64             `json:"at"`
	Name    string            `json:"name,omitempty"`
	Links   string            `json:"links,omitempty"`
	Member  *Member           `json:"member,omitempty"`
	Keeper  NodeID            `json:"keeper,omitempty"`
	Cut     map[string]uint64 `json:"cut,omitempty"` // of a known device: the last record of each of its feeds that the keeper has
	Epoch   uint32            `json:"epoch"`
	Keys    map[NodeID][]byte `json:"keys,omitempty"` // key of this epoch, sealed to every member
	Past    map[uint32][]byte `json:"past,omitempty"` // earlier keys sealed to an admitted member who may read the history
}

// members is the current membership together with its signed history.
type members struct {
	ID       string
	Name     string
	Links    string
	Keeper   NodeID
	Rev      uint64
	Head     string
	Epoch    uint32
	Active   map[NodeID]Member
	Expelled map[NodeID]map[string]uint64
	past     map[NodeID][]spell
	book     []signed
}

// spell is a time during which a device held the same rights.
type spell struct {
	from   uint32 // key epoch: it changes with every admission and expulsion
	rights []string
	cut    map[string]uint64 // the last records of its feeds that the keeper knew then
}

func (m *members) clone() *members {
	c := *m
	c.Active, c.Expelled, c.past, c.book = maps.Clone(m.Active), maps.Clone(m.Expelled), maps.Clone(m.past), slices.Clone(m.book)
	return &c
}

func (m *members) begin(id NodeID, epoch uint32, rights []string, cut map[string]uint64) {
	m.past[id] = append(slices.Clip(m.past[id]), spell{epoch, rights, cut})
}

// could reports whether a device held a right when it wrote something under
// the key of an epoch. A right withdrawn later does not undo what was said.
func (m *members) could(id NodeID, right string, epoch uint32) bool {
	for _, s := range slices.Backward(m.past[id]) {
		if s.from <= epoch {
			return slices.Contains(s.rights, right)
		}
	}
	return false
}

// entitled is could for something said. The key number in a record is what its
// author says: whatever the keeper did not know when it changed the rights is
// judged by the new ones.
func (m *members) entitled(w word, right string) bool {
	for _, s := range slices.Backward(m.past[w.by]) {
		if s.from <= w.era || s.cut != nil && w.seq > s.cut[w.launch] {
			return slices.Contains(s.rights, right)
		}
	}
	return false
}

func validName(name string) error {
	if strings.TrimSpace(name) == "" || len(name) > maxNameBytes || strings.ContainsAny(name, "\r\n\x00") {
		return fmt.Errorf("plexus: a name of 1 to %d bytes on one line is required", maxNameBytes)
	}
	return nil
}

func validMember(m Member) error {
	if _, err := m.ID.Key(); err != nil || len(m.Box) != 32 {
		return errors.New("plexus: malformed member keys")
	}
	return errors.Join(validName(m.Name), validRights(m.Rights))
}

func validRights(rights []string) error {
	for _, r := range rights {
		if !slices.Contains(AllRights, r) {
			return fmt.Errorf("plexus: unknown right %q", r)
		}
	}
	return nil
}

func newEpochKey() ([]byte, error) {
	key := make([]byte, keySize)
	_, err := rand.Read(key)
	return key, err
}

func keyContext(contour string, epoch uint32, to NodeID) string {
	return fmt.Sprintf("%s\n%d\n%s", contour, epoch, to)
}

// parseEntry decodes an entry and checks everything that does not depend on
// the book it belongs to.
func parseEntry(doc signed) (entry, error) {
	var e entry
	if len(doc.Raw) > 1<<20 || json.Unmarshal(doc.Raw, &e) != nil || e.V != 1 || e.Rev == 0 {
		return e, errors.New("plexus: unreadable membership entry")
	}
	return e, doc.verify(membersContext, e.By)
}

// foundMembers opens a book from its first entry.
func foundMembers(doc signed) (*members, error) {
	e, err := parseEntry(doc)
	if err != nil {
		return nil, err
	}
	if e.Op != "found" || e.Rev != 1 || e.Prev != "" || e.Contour != "" || e.Epoch != 1 || e.Member == nil || e.Member.ID != e.By {
		return nil, errors.New("plexus: not the first membership entry")
	}
	if err := errors.Join(validName(e.Name), validMember(*e.Member)); err != nil {
		return nil, err
	}
	return &members{ID: doc.hash(), Name: e.Name, Links: linksOr(e.Links), Keeper: e.By, Rev: 1, Head: doc.hash(), Epoch: 1,
		Active: map[NodeID]Member{e.By: *e.Member}, Expelled: map[NodeID]map[string]uint64{},
		past: map[NodeID][]spell{e.By: {{from: 1, rights: e.Member.Rights}}}, book: []signed{doc}}, nil
}

// readBook opens a whole book.
func readBook(docs []signed) (*members, error) {
	if len(docs) == 0 {
		return nil, errors.New("plexus: an empty membership")
	}
	m, err := foundMembers(docs[0])
	for _, doc := range docs[1:] {
		if err == nil {
			err = m.apply(doc)
		}
	}
	return m, err
}

// parted returns how many entries two books share and whether each went on in
// its own way after that.
func parted(a, b *members) (shared int, split bool) {
	for shared < min(len(a.book), len(b.book)) && a.book[shared].hash() == b.book[shared].hash() {
		shared++
	}
	return shared, shared < min(len(a.book), len(b.book))
}

// outranks decides which of two books that parted counts. They part when the
// keeper comes back from an old copy and goes on writing: the longer one counts
// then. But a book that was handed on never gives way to one that was not, or
// a former keeper could take the contour back.
func (m *members) outranks(other *members, shared int) bool {
	handed := func(m *members) bool {
		return slices.ContainsFunc(m.book[shared:], func(doc signed) bool { e, err := parseEntry(doc); return err == nil && e.Op == "keeper" })
	}
	mine, theirs := handed(m), handed(other)
	if mine || theirs {
		return mine && !theirs
	}
	return m.Rev > other.Rev || m.Rev == other.Rev && m.Head < other.Head
}

func linksOr(mode string) string {
	if mode == LinksSticky {
		return LinksSticky
	}
	return LinksManual
}

// apply adds the next entry. A refused entry leaves the book as it was.
func (m *members) apply(doc signed) error {
	e, err := parseEntry(doc)
	if err != nil {
		return err
	}
	if e.Contour != m.ID || e.Rev != m.Rev+1 || e.Prev != m.Head {
		return fmt.Errorf("plexus: membership entry %d does not follow entry %d", e.Rev, m.Rev)
	}
	if e.By != m.Keeper {
		return errors.New("plexus: only the keeper changes the membership")
	}
	newEpoch := e.Op == "admit" || e.Op == "expel"
	if newEpoch != (e.Epoch == m.Epoch+1) || !newEpoch && e.Epoch != m.Epoch {
		return errors.New("plexus: the contour key must change with every admission and expulsion")
	}
	switch e.Op {
	case "admit":
		if e.Member == nil {
			return errors.New("plexus: malformed member")
		}
		if err := validMember(*e.Member); err != nil {
			return err
		}
		if len(m.Active) >= maxMembers {
			return errors.New("plexus: the contour is full")
		}
		m.Active[e.Member.ID] = *e.Member
		delete(m.Expelled, e.Member.ID)
		m.begin(e.Member.ID, e.Epoch, e.Member.Rights, e.Cut)
	case "expel":
		if e.Member == nil || e.Member.ID == m.Keeper {
			return errors.New("plexus: the keeper cannot be expelled")
		}
		if _, ok := m.Active[e.Member.ID]; !ok {
			return errors.New("plexus: no such member")
		}
		delete(m.Active, e.Member.ID)
		m.Expelled[e.Member.ID] = e.Cut
		if e.Cut == nil {
			e.Cut = map[string]uint64{} // the keeper knew no record of it
		}
		m.begin(e.Member.ID, e.Epoch, nil, e.Cut)
	case "policy":
		if e.Name != "" {
			if err := validName(e.Name); err != nil {
				return err
			}
			m.Name = e.Name
		}
		if e.Links != "" {
			m.Links = linksOr(e.Links)
		}
	case "keeper":
		if _, ok := m.Active[e.Keeper]; !ok {
			return errors.New("plexus: the new keeper is not a member")
		}
		m.Keeper = e.Keeper
	default:
		return fmt.Errorf("plexus: unknown membership change %q", e.Op)
	}
	m.Epoch, m.Rev, m.Head = e.Epoch, e.Rev, doc.hash()
	m.book = append(m.book, doc)
	return nil
}

func (m *members) knows(id NodeID) bool {
	_, active := m.Active[id]
	_, expelled := m.Expelled[id]
	return active || expelled
}

// accepts reports whether a record of this feed position counts.
func (m *members) accepts(author NodeID, feed string, seq uint64) bool {
	if _, ok := m.Active[author]; ok {
		return true
	}
	cut, ok := m.Expelled[author]
	return ok && seq <= cut[feed]
}

// draft fills in the position of the next entry.
func (m *members) draft(by NodeID, op string) entry {
	return entry{V: 1, Contour: m.ID, Rev: m.Rev + 1, Prev: m.Head, Op: op, By: by, At: time.Now().UnixMilli(), Epoch: m.Epoch}
}

// rekey starts a new key epoch for the given members and returns its key.
func (e *entry) rekey(contour string, to map[NodeID]Member) ([]byte, error) {
	key, err := newEpochKey()
	if err != nil {
		return nil, err
	}
	e.Epoch++
	e.Keys = make(map[NodeID][]byte, len(to))
	for id, member := range to {
		if e.Keys[id], err = sealTo(member.Box, key, keyContext(contour, e.Epoch, id)); err != nil {
			return nil, err
		}
	}
	return key, nil
}
