// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"errors"
	"time"
)

const (
	recordsPerMessage = 256 << 10
	recordsPerRequest = 2 << 20
	feedsPerRequest   = 512
	maxOffers         = 1 << 16
	strangerPatience  = 30 * time.Second
	maxStrangers      = 32
)

// adopt makes a connection the link to its node. Two nodes keep one link: of
// two opened from both sides at once, the one the smaller id opened.
func (n *Node) adopt(l *link) bool {
	known := n.knows(l.peer)
	n.mu.Lock()
	if n.ctx.Err() != nil {
		n.mu.Unlock()
		l.close("this device is closing")
		return false
	}
	old := n.links[l.peer]
	if old != nil && old.alive() {
		keep := l.dialed // a second connection I opened myself is not needed
		if old.dialed != l.dialed {
			keep = old.dialed == (n.id < l.peer)
		}
		if keep {
			n.mu.Unlock()
			l.close("already connected")
			return false
		}
	}
	strangers := 0
	for _, other := range n.links {
		if len(other.has) == 0 {
			strangers++
		}
	}
	if !known && !l.dialed && strangers >= maxStrangers {
		n.mu.Unlock()
		l.close("too many unknown devices")
		return false
	}
	n.links[l.peer] = l
	n.mu.Unlock()
	if old != nil {
		old.close("replaced by a new connection")
	}
	n.wg.Go(l.writeLoop)
	l.send(message{T: "hello", Books: n.booksFor(l.peer)})
	return true
}

// booksFor names the contours a node may know this device from.
func (n *Node) booksFor(peer NodeID) map[string]place {
	books := map[string]place{}
	for _, c := range n.all() {
		c.mu.Lock()
		if _, ok := c.m.Active[peer]; ok {
			books[c.id] = place{c.m.Rev, c.m.Head}
		}
		c.mu.Unlock()
	}
	return books
}

// greetAll tells the neighbours where this device is. It is repeated: what a
// disk or a neighbour failed to keep is asked for again.
func (c *contour) greetAll() {
	c.greeted = time.Now()
	c.n.mu.Lock()
	defer c.n.mu.Unlock()
	for peer, l := range c.n.links {
		if _, active := c.m.Active[peer]; active {
			l.send(message{T: "hello", Books: map[string]place{c.id: {c.m.Rev, c.m.Head}}})
		}
	}
}

// spread tells all neighbours about the new membership.
func (n *Node) spread(c *contour) {
	rev := c.m.Rev
	n.mu.Lock()
	defer n.mu.Unlock()
	for peer, l := range n.links {
		_, active := c.m.Active[peer]
		_, expelled := c.m.Expelled[peer]
		if active || expelled {
			l.send(message{T: "hello", Books: map[string]place{c.id: {rev, c.m.Head}}})
			l.send(message{T: "book", Contour: c.id, Docs: c.bookFor(peer, rev-1)})
		}
		if expelled {
			delete(l.has, c.id)
			l.free.Store(l.dialed || len(l.has) > 0)
			c.dropOffers(l) // let in again, it may have none of what it had
		}
	}
}

// bookFor returns membership entries after rev. An expelled node reads up to
// its own expulsion and no further.
func (c *contour) bookFor(peer NodeID, rev uint64) []signed {
	docs := c.m.book[min(rev, uint64(len(c.m.book))):]
	if _, ok := c.m.Active[peer]; ok {
		return docs
	}
	for k, doc := range docs {
		if e, err := parseEntry(doc); err == nil && e.Op == "expel" && e.Member.ID == peer {
			return docs[:k+1]
		}
	}
	return nil
}

func (n *Node) readLoop(l *link, first *message) {
	defer n.lost(l)
	if first != nil {
		n.handle(l, *first)
	}
	for l.alive() {
		m, err := l.receive(n.o.Patience)
		if err != nil {
			l.close(err.Error())
			return
		}
		n.handle(l, m)
	}
}

// lost forgets a link and asks others for what it had promised.
func (n *Node) lost(l *link) {
	n.mu.Lock()
	if n.links[l.peer] == l {
		delete(n.links, l.peer)
	}
	n.mu.Unlock()
	n.o.Log("plexus: link to %s is closed: %s", l.peer.Short(), l.reason)
	for _, c := range n.all() {
		c.forget(l)
		n.notify(c.id)
	}
	n.poke()
}

// forget drops what a neighbour offered and asks the others for it.
func (c *contour) forget(l *link) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dropOffers(l)
}

func (c *contour) dropOffers(l *link) {
	delete(c.offers, l)
	if r := c.asking[l]; r != nil {
		for feed := range r.have {
			delete(c.asked, feed)
		}
	}
	delete(c.asking, l)
	c.pull()
}

func (n *Node) handle(l *link, m message) {
	switch m.T {
	case "hello":
		n.greet(l, m.Books)
	case "beat":
		n.heard(l, m)
	case "join":
		n.askedToJoin(l, m.Join)
	case "joined", "refused", "code":
		l.answerJoin(m)
	case "ask", "book":
		c, err := n.contour(m.Contour)
		if err != nil {
			return
		}
		if m.T == "ask" {
			c.mu.Lock()
			docs := c.bookFor(l.peer, m.Rev)
			c.mu.Unlock()
			if len(docs) > 0 {
				l.send(message{T: "book", Contour: c.id, Docs: docs})
			}
			return
		}
		changed, answer, err := c.learn(l.peer, m.Docs)
		if err != nil {
			n.o.Log("plexus: membership from %s: %v", l.peer.Short(), err)
		}
		if answer != nil {
			l.send(*answer)
		}
		if changed {
			c.mu.Lock()
			n.spread(c)
			c.mu.Unlock()
		}
	default:
		c, err := n.contour(m.Contour)
		if err != nil || !n.shares(l, c.id) {
			return
		}
		switch m.T {
		case "bye":
			n.mu.Lock()
			delete(l.has, c.id)
			if p, ok := n.seen[c.id][l.peer]; ok { // its last beat may still come through others
				n.seen[c.id][l.peer] = presence{beat: p.beat, sig: p.sig, gone: true}
			}
			n.mu.Unlock()
			c.forget(l)
			n.notify(c.id)
		case "heads":
			c.offered(l, m.Heads)
		case "want":
			c.deliver(l, m.Heads)
		case "recs":
			c.arrived(l, m)
		case "rpc":
			n.packetFrom(l, c, m)
		}
	}
}

func (n *Node) shares(l *link, contour string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return l.has[contour]
}

// greet compares the membership both sides know and starts the exchange.
func (n *Node) greet(l *link, books map[string]place) {
	for id, at := range books {
		c, err := n.contour(id)
		if err != nil {
			continue
		}
		c.mu.Lock()
		_, active := c.m.Active[l.peer]
		if at.Rev > c.m.Rev {
			l.send(message{T: "ask", Contour: id, Rev: c.m.Rev})
		} else if at.Rev == c.m.Rev && at.Head != c.m.Head {
			l.send(message{T: "ask", Contour: id}) // the books parted: compare them whole
		} else if docs := c.bookFor(l.peer, at.Rev); len(docs) > 0 {
			l.send(message{T: "book", Contour: id, Docs: docs})
		} else if c.mark.Told < at.Rev {
			c.mark.Told = at.Rev
			n.saveMark(id, c.mark)
		}
		if active {
			l.free.Store(true)
			n.mu.Lock()
			first := !l.has[id]
			l.has[id] = true
			if first {
				// The other side may have greeted before it knew that I am here.
				l.send(message{T: "hello", Books: map[string]place{id: {c.m.Rev, c.m.Head}}})
				l.send(n.beatsFor(id, l))
			}
			n.mu.Unlock()
			c.offer(l, first)
		}
		c.mu.Unlock()
	}
}

// offer names the records a neighbour has not said it has. The first time it
// also says that there are none.
func (c *contour) offer(l *link, first bool) {
	heads := map[string]uint64{}
	for feed, count := range c.j.heads() {
		if c.offers[l][feed] < count {
			heads[feed.String()] = count
		}
	}
	if len(heads) > 0 || first {
		l.send(message{T: "heads", Contour: c.id, Heads: heads})
	}
}

// announce tells neighbours that a feed grew. They ask for the records, so
// every record reaches a node once however many paths there are. For those who
// have it already it is a confirmation.
func (n *Node) announce(c *contour, feed feedID) {
	count := c.j.length(feed)
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, l := range n.links {
		if l.has[c.id] {
			l.send(message{T: "heads", Contour: c.id, Heads: map[string]uint64{feed.String(): count}})
		}
	}
}

func (c *contour) offered(l *link, heads map[string]uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !l.alive() {
		return
	}
	offers := c.offers[l]
	if offers == nil {
		offers = map[feedID]uint64{}
		c.offers[l] = offers
	}
	doubt := false
	for name, count := range heads {
		feed, err := parseFeedID(name)
		if err != nil || len(offers) >= maxOffers || !c.m.knows(feed.Author) {
			continue
		}
		offers[feed] = max(offers[feed], count)
		doubt = doubt || feed.Author == c.n.id && c.lost(feed.Launch, count)
	}
	if doubt {
		c.inquireOf(l.peer) // anybody can name a number
	}
	if !c.met[l.peer] {
		c.met[l.peer] = true
		c.poke()
	}
	c.pull()
}

// pull asks each idle neighbour for records nobody else is bringing: first for
// my own lost ones, because nothing is done before they are back.
func (c *contour) pull() {
	for l, offers := range c.offers {
		if c.asking[l] != nil || !l.alive() {
			continue
		}
		want, r := map[string]uint64{}, &request{time.Now(), map[feedID]uint64{}}
		for _, mine := range []bool{true, false} {
			for feed, count := range offers {
				have := c.j.length(feed)
				if (feed.Author == c.n.id) != mine || count <= have || len(want) == feedsPerRequest || c.asked[feed] != nil || !c.m.accepts(feed.Author, feed.Launch, have+1) {
					continue
				}
				want[feed.String()], r.have[feed], c.asked[feed] = have+1, have, l
			}
			if len(want) > 0 {
				break
			}
		}
		if len(want) > 0 {
			c.asking[l] = r
			l.send(message{T: "want", Contour: c.id, Heads: want})
		}
	}
}

// answered ends a request. A feed the neighbour could not give is not asked
// for again until it is offered again; nor is any, if it brought nothing.
func (c *contour) answered(l *link, silent bool, failed map[string]uint64) {
	r := c.asking[l]
	if r == nil {
		return
	}
	nothing := true
	for feed, have := range r.have {
		nothing = nothing && c.j.length(feed) == have
	}
	for feed := range r.have {
		if _, bad := failed[feed.String()]; (bad || nothing || silent) && c.offers[l][feed] > c.j.length(feed) {
			delete(c.offers[l], feed)
		}
		delete(c.asked, feed)
	}
	delete(c.asking, l)
}

// deliver answers a request with as much as fits and says when it is done.
func (c *contour) deliver(l *link, want map[string]uint64) {
	budget, failed := recordsPerRequest, map[string]uint64{}
	for name, from := range want {
		feed, err := parseFeedID(name)
		if err != nil || budget <= 0 {
			continue
		}
		c.mu.Lock()
		records, err := c.j.read(feed, from, c.j.length(feed), recordsPerMessage)
		c.mu.Unlock()
		if err != nil {
			c.n.o.Log("plexus: %v", err)
			failed[name] = from
			continue
		}
		for _, r := range records {
			budget -= len(r.Body) + len(r.Head.Raw)
		}
		if len(records) > 0 {
			l.send(message{T: "recs", Contour: c.id, Feed: name, Records: records})
		}
	}
	l.send(message{T: "recs", Contour: c.id, Done: true, Heads: failed})
}

func (c *contour) arrived(l *link, m message) {
	if m.Done {
		c.mu.Lock()
		c.answered(l, false, m.Heads)
		c.pull()
		c.mu.Unlock()
		return
	}
	feed, err := parseFeedID(m.Feed)
	stored := 0
	if err == nil {
		stored, err = c.receive(feed, m.Records)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := c.asking[l]; r != nil && stored > 0 {
		if _, asked := r.have[feed]; asked {
			r.at = time.Now() // it is slow, not silent
		}
	}
	if err != nil {
		c.n.o.Log("plexus: records from %s: %v", l.peer.Short(), err)
		if errors.Is(err, errForked) {
			c.fault("journal", err.Error())
		}
		if offers := c.offers[l]; offers != nil {
			delete(offers, feed) // asking again would bring the same
		}
		return
	}
	c.n.announce(c, feed)
}
