// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/quardexus/dexus/internal/ownfile"
)

// Options of a node.
type Options struct {
	Dir     string // journals and keys
	MarkDir string // how long my feeds were; best where a restored backup does not reach
	Signer  Signer
	// Protect and Reveal seal secrets of this node for its own disk.
	Protect, Reveal func([]byte) ([]byte, error)
	Host            Host
	Dial            func(ctx context.Context, addr string) (net.Conn, error)
	Addresses       func() []string // how other devices can reach this one
	Log             func(format string, args ...any)

	Beat     time.Duration // how often a node says it is there
	Patience time.Duration // silence after which it counts as gone
	Stagger  time.Duration // between two candidates for an orphaned task

	fail  func() error // tests: the disk refuses
	quota int64        // how much of this disk the records of one other device may take
}

// MarkDir is a place for the marks of a node that keeps its journals in dir: an
// old copy of dir that is brought back does not bring them back.
func MarkDir(dir string) string {
	base, err := os.UserCacheDir()
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(dir))
	return filepath.Join(base, "plexus", hex.EncodeToString(sum[:8]))
}

func (o *Options) defaults() error {
	if o.Dir == "" || o.Signer == nil || o.Host == nil {
		return errors.New("plexus: a directory, a key and a host are required")
	}
	same := func(b []byte) ([]byte, error) { return b, nil }
	if o.Protect == nil {
		o.Protect = same
	}
	if o.Reveal == nil {
		o.Reveal = same
	}
	if o.MarkDir == "" {
		o.MarkDir = o.Dir
	}
	if o.Dial == nil {
		o.Dial = func(ctx context.Context, addr string) (net.Conn, error) {
			return (&net.Dialer{Timeout: handshakeTimeout}).DialContext(ctx, "tcp", addr)
		}
	}
	if o.Addresses == nil {
		o.Addresses = func() []string { return nil }
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if o.Beat <= 0 {
		o.Beat = 5 * time.Second
	}
	if o.Patience <= 0 {
		o.Patience = 45 * time.Second
	}
	if o.quota <= 0 {
		o.quota = maxAuthorBytes
	}
	if o.Stagger <= 0 {
		o.Stagger = 10 * time.Second
	}
	return nil
}

// Node is this device in all its contours.
type Node struct {
	o    Options
	id   NodeID
	cert tls.Certificate
	box  *ecdh.PrivateKey
	ctx  context.Context
	end  context.CancelFunc
	wg   sync.WaitGroup

	mu       sync.Mutex
	contours map[string]*contour
	links    map[NodeID]*link
	seen     map[string]map[NodeID]presence
	beat     uint64
	first    uint64            // the first beat of this start
	beatSigs map[string][]byte // of the present beat, by contour
	busy     map[string]bool   // resources of this device being changed
	state    nodeState
	dials    map[string]*dialing
	listener net.Listener
	arriving map[net.Conn]bool // connections that have not introduced themselves
	calls    map[string]*calling
	serving  map[string]context.CancelFunc
	requests map[string]*joinPending
	joins    map[string]*joinAttempt
	dirty    map[string]bool // contours whose change the host has not been told
	notice   chan struct{}
	answers  map[string]*inference
	passport Passport
}

// nodeState is what this device keeps about its connections.
type nodeState struct {
	Box     []byte            `json:"box"`
	Links   []ManualLink      `json:"links"`
	Invites []invite          `json:"invites"`
	Known   map[NodeID]string `json:"known"` // the address that worked last
}

// ManualLink is a connection a person set up.
type ManualLink struct {
	Addr string `json:"addr"`
	Node NodeID `json:"node,omitempty"` // who answered there
}

type presence struct {
	beat uint64
	sig  []byte // by the device itself: others pass it on
	at   time.Time
	via  *link
	gone bool // its silence has been announced
}

// New opens all contours of this device. It connects nowhere until it has
// links, and accepts nobody until Serve.
func New(o Options) (*Node, error) {
	if err := o.defaults(); err != nil {
		return nil, err
	}
	cert, err := certificate(o.Signer)
	if err != nil {
		return nil, err
	}
	n := &Node{o: o, id: IDOf(o.Signer.Public()), cert: cert, contours: map[string]*contour{}, links: map[NodeID]*link{},
		seen: map[string]map[NodeID]presence{}, busy: map[string]bool{}, dials: map[string]*dialing{}, calls: map[string]*calling{},
		arriving: map[net.Conn]bool{}, serving: map[string]context.CancelFunc{}, requests: map[string]*joinPending{}, joins: map[string]*joinAttempt{},
		dirty: map[string]bool{}, notice: make(chan struct{}, 1), answers: map[string]*inference{}}
	n.beatSigs = map[string][]byte{}
	n.first = uint64(time.Now().UnixMilli())
	n.beat = n.first
	n.ctx, n.end = context.WithCancel(context.Background())
	if err := n.loadState(); err != nil {
		return nil, err
	}
	names, err := os.ReadDir(o.Dir)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if _, err := os.Stat(filepath.Join(o.Dir, name.Name(), "contour.json")); err != nil {
			continue
		}
		c, err := n.openContour(name.Name())
		if errors.Is(err, errNotItsFolder) {
			o.Log("plexus: %s is a copy of another contour and is not used", filepath.Join(o.Dir, name.Name()))
			continue
		}
		if err != nil {
			n.Close()
			return nil, err
		}
		n.mu.Lock()
		n.contours[c.id] = c
		n.mu.Unlock()
	}
	n.wg.Go(n.beatLoop)
	n.wg.Go(n.dialLoop)
	n.wg.Go(n.noticeLoop)
	return n, nil
}

// ID is the public name of this device.
func (n *Node) ID() NodeID { return n.id }

func (n *Node) loadState() error {
	if err := os.MkdirAll(n.o.Dir, 0o700); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(n.o.Dir, "node.json"))
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &n.state); err != nil {
			return fmt.Errorf("plexus: node.json: %w", err)
		}
		secret, err := n.o.Reveal(n.state.Box)
		if err != nil {
			return fmt.Errorf("plexus: the key of this device: %w", err)
		}
		n.box, err = ecdh.X25519().NewPrivateKey(secret)
		if err != nil {
			return err
		}
	case os.IsNotExist(err):
		if n.box, err = ecdh.X25519().GenerateKey(rand.Reader); err != nil {
			return err
		}
		if n.state.Box, err = n.o.Protect(n.box.Bytes()); err != nil {
			return err
		}
		if err := n.saveState(); err != nil {
			return err
		}
	default:
		return err
	}
	if n.state.Known == nil {
		n.state.Known = map[NodeID]string{}
	}
	return nil
}

// saveState is called with the node locked.
func (n *Node) saveState() error {
	raw, err := json.Marshal(n.state)
	if err != nil {
		return err
	}
	return ownfile.Write(filepath.Join(n.o.Dir, "node.json"), raw)
}

func (n *Node) markPath(contour string) string {
	return filepath.Join(n.o.MarkDir, contour+".mark")
}

func (n *Node) loadMark(contour string) mark {
	var m mark
	if raw, err := os.ReadFile(n.markPath(contour)); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	if m.Feeds == nil {
		m.Feeds = map[string]uint64{}
	}
	return m
}

// saveMark may lose the last value in a power cut; a mark that is too low is
// harmless, one that is too high is not possible.
func (n *Node) saveMark(contour string, m mark) {
	raw, err := json.Marshal(m)
	if err == nil {
		if err = os.MkdirAll(n.o.MarkDir, 0o700); err == nil {
			tmp := n.markPath(contour) + ".tmp"
			if err = os.WriteFile(tmp, raw, 0o600); err == nil {
				err = os.Rename(tmp, n.markPath(contour))
			}
		}
	}
	if err != nil {
		n.o.Log("plexus: mark of %s: %v", contour, err)
	}
}

// Close stops all work and waits for it.
func (n *Node) Close() {
	n.StopServing()
	n.end()
	n.mu.Lock()
	links := slices.Collect(maps.Values(n.links))
	for conn := range n.arriving {
		_ = conn.Close()
	}
	n.mu.Unlock()
	for _, l := range links {
		l.close("this device is closing")
	}
	n.wg.Wait()
	for _, c := range n.all() {
		c.mu.Lock()
		c.closed = true // the host may still hold the node
		if c.unsaved {
			c.saveSightings()
		}
		if err := c.j.close(); err != nil {
			n.o.Log("plexus: journal of %s: %v", c.id, err)
		}
		c.mu.Unlock()
	}
}

func (n *Node) all() []*contour {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.SortedFunc(maps.Values(n.contours), func(a, b *contour) int {
		if a.id < b.id {
			return -1
		}
		return 1
	})
}

var errNoContour = errors.New("plexus: no such contour")

func (n *Node) contour(id string) (*contour, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if c := n.contours[id]; c != nil {
		return c, nil
	}
	return nil, errNoContour
}

// keysFor opens the contour keys an entry carries for this device.
func (n *Node) keysFor(contour string, e entry) map[uint32][]byte {
	out := map[uint32][]byte{}
	if e.Op == "found" {
		contour = "" // sealed before the contour had an id
	}
	open := func(epoch uint32, sealed []byte) {
		if key, err := openFrom(n.box, sealed, keyContext(contour, epoch, n.id)); err == nil && len(key) == keySize {
			out[epoch] = key
		}
	}
	if sealed := e.Keys[n.id]; sealed != nil {
		open(e.Epoch, sealed)
	}
	if e.Op == "admit" && e.Member != nil && e.Member.ID == n.id {
		for epoch, sealed := range e.Past {
			open(epoch, sealed)
		}
	}
	return out
}

// acquire takes resources of this device for one action; all or none.
func (n *Node) acquire(resources []string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, r := range resources {
		if n.busy[r] {
			return false
		}
	}
	for _, r := range resources {
		n.busy[r] = true
	}
	return true
}

func (n *Node) release(resources []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, r := range resources {
		delete(n.busy, r)
	}
	for _, c := range n.contours {
		c.poke()
	}
}

func (n *Node) notify(contour string) {
	n.mu.Lock()
	n.dirty[contour] = true
	n.mu.Unlock()
	select {
	case n.notice <- struct{}{}:
	default:
	}
}

func (n *Node) noticeLoop() {
	for {
		select {
		case <-n.notice:
		case <-n.ctx.Done():
			return
		}
		n.mu.Lock()
		dirty := slices.Sorted(maps.Keys(n.dirty))
		clear(n.dirty)
		n.mu.Unlock()
		for _, id := range dirty {
			n.o.Host.Changed(id)
		}
	}
}

// knows reports whether a key belongs to a member of any contour here.
func (n *Node) knows(id NodeID) bool {
	for _, c := range n.all() {
		c.mu.Lock()
		_, ok := c.m.Active[id]
		c.mu.Unlock()
		if ok {
			return true
		}
	}
	return false
}

// sees reports whether a member was heard from lately, directly or through others.
func (n *Node) sees(contour string, id NodeID) bool {
	if id == n.id {
		return true
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	p, ok := n.seen[contour][id]
	return ok && time.Since(p.at) <= n.o.Patience
}

// hearing keeps a neighbour present whose signs of life wait behind a long message.
func (n *Node) hearing(l *link) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for contour := range l.has {
		if p, ok := n.seen[contour][l.peer]; ok && !p.gone {
			p.at = time.Now()
			n.seen[contour][l.peer] = p
		}
	}
}

// heardOf is the last beat of a member that reached this device.
func (n *Node) heardOf(contour string, id NodeID) uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	if id == n.id {
		return n.beat
	}
	return n.seen[contour][id].beat
}

// thisStart reports whether this device sent a beat since it started.
func (n *Node) thisStart(beat uint64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return beat >= n.first && beat <= n.beat
}

// route is the neighbour that leads to a member: the member itself, or whoever
// brought its last sign of life first.
func (n *Node) route(contour string, to NodeID) *link {
	n.mu.Lock()
	defer n.mu.Unlock()
	if l := n.links[to]; l != nil && l.alive() && l.has[contour] {
		return l
	}
	if p, ok := n.seen[contour][to]; ok && time.Since(p.at) <= n.o.Patience && p.via != nil && p.via.alive() {
		return p.via
	}
	return nil
}

func (n *Node) beatLoop() {
	tick := time.NewTicker(n.o.Beat)
	defer tick.Stop()
	for {
		n.mu.Lock()
		n.beat = max(n.beat+1, uint64(time.Now().UnixMilli()))
		clear(n.beatSigs)
		for _, l := range n.links {
			for contour := range l.has {
				l.send(n.beatsFor(contour, l))
			}
			if len(l.has) == 0 {
				l.send(message{T: "beat"})
			}
		}
		silent := n.silent()
		n.mu.Unlock()
		for _, contour := range silent {
			n.notify(contour)
		}
		select {
		case <-tick.C:
		case <-n.ctx.Done():
			return
		}
	}
}

// silent names the contours in which a member has just fallen silent.
func (n *Node) silent() (contours []string) {
	for contour, seen := range n.seen {
		for id, p := range seen {
			if !p.gone && time.Since(p.at) > n.o.Patience {
				p.gone = true
				seen[id] = p
				contours = append(contours, contour)
			}
		}
	}
	return contours
}

// beatsFor also tells a neighbour its own last beat: its clock may have gone
// back since, and until it counts on from there nobody would hear it.
func (n *Node) beatsFor(contour string, to *link) message {
	if n.beatSigs[contour] == nil {
		doc, err := signRaw(n.o.Signer, beatContext, beatText(contour, n.beat))
		if err != nil {
			n.o.Log("plexus: a sign of life is not signed: %v", err)
		}
		n.beatSigs[contour] = doc.Sig
	}
	m := message{T: "beat", Contour: contour, Beats: map[NodeID]uint64{n.id: n.beat}, Sigs: map[NodeID][]byte{n.id: n.beatSigs[contour]}}
	for id, p := range n.seen[contour] {
		if id == to.peer || p.via != to && time.Since(p.at) <= n.o.Patience {
			m.Beats[id], m.Sigs[id] = p.beat, p.sig
		}
	}
	return m
}

const beatContext = "plexus.beat.v1"

func beatText(contour string, beat uint64) []byte { return fmt.Appendf(nil, "%s\n%d", contour, beat) }

func (n *Node) heard(l *link, m message) {
	contour := m.Contour
	c, err := n.contour(contour)
	if err != nil {
		return
	}
	c.mu.Lock()
	members := make(map[NodeID]bool, len(c.m.Active))
	for id := range c.m.Active {
		members[id] = true
	}
	c.mu.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if !l.has[contour] || !members[l.peer] {
		return
	}
	seen := n.seen[contour]
	if seen == nil {
		seen = map[NodeID]presence{}
		n.seen[contour] = seen
	}
	appeared := false
	for id, beat := range m.Beats {
		p, sig, mine := seen[id], m.Sigs[id], id == n.id
		switch {
		case mine && beat <= n.beat, !mine && !members[id]:
			continue
		case sig != nil: // only a device itself says that it lives
			if !mine && p.sig != nil && beat <= p.beat || (signed{beatText(contour, beat), sig}).verify(beatContext, id) != nil {
				continue
			}
		case mine, beat <= p.beat, p.sig != nil && id != l.peer:
			continue // an earlier version does not sign: others are believed until the first signature
		}
		if mine { // it is from an earlier start
			n.beat = beat + 1
			n.first = n.beat
			clear(n.beatSigs)
			continue
		}
		appeared = appeared || time.Since(p.at) > n.o.Patience
		seen[id] = presence{beat: beat, sig: sig, at: time.Now(), via: l}
	}
	if appeared {
		// Good news travel at once: the others may be waiting for this device.
		for _, other := range n.links {
			if other != l && other.has[contour] {
				other.send(n.beatsFor(contour, other))
			}
		}
		c.poke()
		n.dirty[contour] = true
		select {
		case n.notice <- struct{}{}:
		default:
		}
	}
}
