// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"errors"
	"net"
	"slices"
	"time"
)

const (
	firstRetry      = time.Second
	lastRetry       = time.Minute
	addressTTL      = 24 * time.Hour
	addressRenew    = 6 * time.Hour
	maxAddresses    = 16
	maxAddrLength   = 256
	maxArriving     = 64
	maxArrivingFrom = 16
)

// dialing is the state of one address this device connects to.
type dialing struct {
	next  time.Time
	delay time.Duration
	busy  bool
	err   string
}

// Serve accepts connections until the listener is closed.
func (n *Node) Serve(listener net.Listener) error {
	n.mu.Lock()
	if n.listener != nil || n.ctx.Err() != nil {
		n.mu.Unlock()
		return errors.New("plexus: already serving or closed")
	}
	n.listener = listener
	n.mu.Unlock()
	n.wg.Go(func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) || n.ctx.Err() != nil {
					return
				}
				n.o.Log("plexus: accept: %v", err)
				select {
				case <-time.After(time.Second):
				case <-n.ctx.Done():
					return
				}
				continue
			}
			n.mu.Lock()
			full := len(n.arriving) >= maxArriving || n.arrivingFrom(raw) >= maxArrivingFrom || n.ctx.Err() != nil
			if !full {
				n.arriving[raw] = true
			}
			n.mu.Unlock()
			if full {
				_ = raw.Close()
				continue
			}
			n.wg.Go(func() { n.accept(raw) })
		}
	})
	return nil
}

// arrivingFrom counts the connections of one computer that have not introduced
// themselves: alone it must not use up the places of all.
func (n *Node) arrivingFrom(raw net.Conn) int {
	host := func(c net.Conn) string {
		name, _, err := net.SplitHostPort(c.RemoteAddr().String())
		if err != nil {
			return ""
		}
		return name
	}
	from, count := host(raw), 0
	for other := range n.arriving {
		if from != "" && host(other) == from {
			count++
		}
	}
	return count
}

// StopServing closes the listener; existing links stay.
func (n *Node) StopServing() {
	n.mu.Lock()
	listener := n.listener
	n.listener = nil
	n.mu.Unlock()
	if listener != nil {
		_ = listener.Close()
	}
}

func (n *Node) accept(raw net.Conn) {
	l, err := n.open(n.ctx, raw, "", "", false)
	var first message
	if err == nil {
		// The caller speaks first: it may find that it is already connected.
		first, err = l.receive(min(handshakeTimeout, n.o.Patience))
	}
	n.mu.Lock()
	delete(n.arriving, raw)
	n.mu.Unlock()
	if l == nil {
		return // scanners and strangers learn nothing and leave no trace
	}
	if err != nil || first.T != "hello" && first.T != "join" {
		l.close("no greeting")
		return
	}
	if !n.adopt(l) {
		return
	}
	n.watchStranger(l)
	n.readLoop(l, &first)
}

// watchStranger closes a link whose key belongs to no contour and waits for
// no admission.
func (n *Node) watchStranger(l *link) {
	if n.knows(l.peer) {
		return
	}
	n.wg.Go(func() {
		for {
			select {
			case <-time.After(strangerPatience):
			case <-l.closed:
				return
			case <-n.ctx.Done():
				return
			}
			if n.knows(l.peer) {
				return
			}
			if !n.admitting(l) {
				l.close("not a member of any contour here")
				return
			}
		}
	})
}

// connect opens a link to an address.
func (n *Node) connect(ctx context.Context, addr string, expect NodeID) (*link, error) {
	raw, err := n.o.Dial(ctx, addr)
	if err != nil {
		return nil, err
	}
	l, err := n.open(ctx, raw, addr, expect, true)
	if err != nil {
		return nil, err
	}
	if !n.adopt(l) {
		return l, errConnected
	}
	n.wg.Go(func() { n.readLoop(l, nil) })
	return l, nil
}

var errConnected = errors.New("plexus: already connected")

func (n *Node) poke() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, d := range n.dials {
		if !d.busy && d.delay > firstRetry {
			d.delay, d.next = firstRetry, time.Now().Add(firstRetry)
		}
	}
}

// target is an address worth dialing and who should answer there.
type target struct {
	addr string
	node NodeID
}

// targets lists what is not connected yet. A manual contour adds nothing to
// the links people set up. In a sticky one the members dial each other.
func (n *Node) targets() []target {
	n.mu.Lock()
	var out []target
	listed := map[target]bool{}
	up := map[NodeID]bool{}
	for id, l := range n.links {
		up[id] = l.alive()
	}
	for _, m := range n.state.Links {
		if m.Node == "" || !up[m.Node] {
			t := target{m.Addr, m.Node}
			listed[t] = true
			out = append(out, t)
		}
	}
	known := map[NodeID]string{}
	for id, addr := range n.state.Known {
		known[id] = addr
	}
	n.mu.Unlock()
	for _, c := range n.all() {
		c.mu.Lock()
		if c.m.Links == LinksSticky && !c.expelledSelf() {
			for id := range c.m.Active {
				if id == n.id || up[id] {
					continue
				}
				list := []string{}
				if addr := known[id]; addr != "" {
					list = append(list, addr) // what worked last is tried first
				}
				if a := c.v.addrs[id].value; a.Expires > time.Now().UnixMilli() {
					list = append(list, a.List...)
				}
				for _, addr := range list {
					if t := (target{addr, id}); !listed[t] {
						listed[t] = true
						out = append(out, t)
					}
				}
			}
		}
		c.mu.Unlock()
	}
	return out
}

func (c *contour) expelledSelf() bool {
	_, ok := c.m.Active[c.n.id]
	return !ok
}

func (n *Node) dialLoop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		n.tellAddresses()
		trying := map[NodeID]bool{}
		for _, t := range n.targets() {
			key := t.addr + "\n" + string(t.node)
			n.mu.Lock()
			d := n.dials[key]
			if d == nil {
				d = &dialing{delay: firstRetry}
				n.dials[key] = d
			}
			start := !d.busy && !time.Now().Before(d.next) && !(t.node != "" && trying[t.node])
			trying[t.node] = trying[t.node] || d.busy || start
			d.busy = d.busy || start
			n.mu.Unlock()
			if start {
				n.wg.Go(func() { n.dial(t, d) })
			}
		}
		select {
		case <-tick.C:
		case <-n.ctx.Done():
			return
		}
	}
}

func (n *Node) dial(t target, d *dialing) {
	l, err := n.connect(n.ctx, t.addr, t.node)
	n.mu.Lock()
	defer n.mu.Unlock()
	d.busy = false
	if errors.Is(err, errConnected) {
		n.remember(t.addr, l.peer) // the same device under another address
	}
	if err != nil {
		d.err = err.Error()
		d.next = time.Now().Add(d.delay)
		d.delay = min(2*d.delay, lastRetry)
		return
	}
	d.err, d.delay, d.next = "", firstRetry, time.Now().Add(firstRetry)
	n.remember(t.addr, l.peer)
}

// remember notes who answers at an address and that it worked.
func (n *Node) remember(addr string, peer NodeID) {
	changed := n.state.Known[peer] != addr
	n.state.Known[peer] = addr
	for k := range n.state.Links {
		if m := &n.state.Links[k]; m.Addr == addr && m.Node == "" {
			m.Node, changed = peer, true
		}
	}
	if changed {
		if err := n.saveState(); err != nil {
			n.o.Log("plexus: %v", err)
		}
	}
}

// tellAddresses publishes how to reach this device, only in sticky contours.
func (n *Node) tellAddresses() {
	var list []string
	for _, c := range n.all() {
		c.mu.Lock()
		if c.m.Links == LinksSticky && c.keys[c.m.Epoch] != nil && !c.expelledSelf() && c.behind() == 0 {
			if list == nil {
				list = cleanAddresses(n.o.Addresses())
			}
			old := c.v.addrs[n.id].value
			renew := old.Expires < time.Now().Add(addressTTL-addressRenew).UnixMilli()
			if !slices.Equal(old.List, list) || renew && len(list) > 0 {
				_ = c.commit(item{kindAddresses, addresses{list, time.Now().Add(addressTTL).UnixMilli()}})
			}
		}
		c.mu.Unlock()
	}
}

func cleanAddresses(list []string) []string {
	out := []string{}
	for _, addr := range list {
		if _, _, err := net.SplitHostPort(addr); err == nil && len(addr) <= maxAddrLength && len(out) < maxAddresses {
			out = append(out, addr)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// AddLink sets up a connection by hand; it is kept until RemoveLink.
func (n *Node) AddLink(addr string) error {
	if len(cleanAddresses([]string{addr})) == 0 {
		return errors.New("plexus: an address looks like host:port")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if slices.ContainsFunc(n.state.Links, func(m ManualLink) bool { return m.Addr == addr }) {
		return nil
	}
	n.state.Links = append(n.state.Links, ManualLink{Addr: addr})
	return n.saveState()
}

// RemoveLink forgets a connection set up by hand and closes it.
func (n *Node) RemoveLink(addr string) error {
	n.mu.Lock()
	var open []*link
	n.state.Links = slices.DeleteFunc(n.state.Links, func(m ManualLink) bool { return m.Addr == addr })
	for _, l := range n.links {
		if l.dialed && l.addr == addr {
			open = append(open, l)
		}
	}
	err := n.saveState()
	n.mu.Unlock()
	for _, l := range open {
		l.close("removed by hand")
	}
	return err
}

// LinkState describes one connection or one address being tried.
type LinkState struct {
	Addr   string    `json:"addr,omitempty"`
	Node   NodeID    `json:"node,omitempty"`
	Manual bool      `json:"manual"`
	Up     bool      `json:"up"`
	Dialed bool      `json:"dialed"`
	Since  time.Time `json:"since,omitzero"`
	Error  string    `json:"error,omitempty"`
}

// Links lists connections and the addresses that do not answer.
func (n *Node) Links() []LinkState {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []LinkState
	shown := map[NodeID]bool{}
	for _, m := range n.state.Links {
		s := LinkState{Addr: m.Addr, Node: m.Node, Manual: true}
		if l := n.links[m.Node]; l != nil && l.alive() {
			s.Up, s.Dialed, s.Since = true, l.dialed, l.since
			shown[m.Node] = true
		} else if d := n.dials[m.Addr+"\n"+string(m.Node)]; d != nil {
			s.Error = d.err
		}
		out = append(out, s)
	}
	for id, l := range n.links {
		if !shown[id] && l.alive() {
			out = append(out, LinkState{Addr: l.addr, Node: id, Up: true, Dialed: l.dialed, Since: l.since})
		}
	}
	slices.SortFunc(out, func(a, b LinkState) int {
		if a.Addr+string(a.Node) < b.Addr+string(b.Node) {
			return -1
		}
		return 1
	})
	return out
}
