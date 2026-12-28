// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	invitePrefix = "plexus1:"
	inviteTTL    = 15 * time.Minute
	maxInvites   = 32
)

// invite is a one-time right to ask for admission.
type invite struct {
	Contour string `json:"c"`
	Secret  []byte `json:"s"`
	Expires int64  `json:"e"`
}

// inviteText is what a person carries to the new device.
type inviteText struct {
	invite
	Name   string   `json:"n"`
	Keeper NodeID   `json:"k"`
	Addrs  []string `json:"a"`
}

type joinRequest struct {
	ID      string `json:"id,omitempty"` // repeated in every answer
	Contour string `json:"c"`
	Proof   []byte `json:"proof"`
	Name    string `json:"name"`
	Box     []byte `json:"box"`
	System  string `json:"system,omitempty"`
}

// JoinRequest is a device waiting for a person to let it in.
type JoinRequest struct {
	ID      string `json:"id"`
	Contour string `json:"contour"`
	Node    NodeID `json:"node"`
	Name    string `json:"name"`
	System  string `json:"system,omitempty"`
	Code    string `json:"code"` // must equal the code on the new device
	At      int64  `json:"at"`
}

type joinPending struct {
	JoinRequest
	box     []byte
	secret  []byte
	expires int64
	link    *link
	asked   string // the id the new device gave its request
}

func (p *joinPending) answer(m message) {
	m.Contour, m.Req = p.Contour, p.asked
	p.link.send(m)
}

// JoinState is an admission this device asked for.
type JoinState struct {
	Contour string `json:"contour"`
	Name    string `json:"name"`
	Code    string `json:"code,omitempty"`
	State   string `json:"state"` // connecting, waiting, joined, refused, failed
	Error   string `json:"error,omitempty"`
}

type joinAttempt struct {
	JoinState
	accept bool
	cancel context.CancelFunc
}

// Found creates a contour with this device as its first member and keeper.
func (n *Node) Found(name, device string) (string, error) {
	if err := errors.Join(validName(name), validName(device)); err != nil {
		return "", err
	}
	me := Member{ID: n.id, Name: device, Box: n.box.PublicKey().Bytes(), Rights: AllRights}
	e := entry{V: 1, Rev: 1, Op: "found", By: n.id, At: time.Now().UnixMilli(), Name: name, Links: LinksManual, Member: &me}
	// The first entry has no contour id yet: its own hash becomes the id. The
	// key is bound to the founder instead.
	key, err := e.rekey("", map[NodeID]Member{n.id: me})
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	doc, err := signRaw(n.o.Signer, membersContext, raw)
	if err != nil {
		return "", err
	}
	m, err := foundMembers(doc)
	if err != nil {
		return "", err
	}
	return m.ID, n.enter(m, map[uint32][]byte{1: key}, true, false)
}

// enter starts a contour this device has just become a member of. accept lets
// the others act on it. again means it was there before and may have left its
// records behind.
func (n *Node) enter(m *members, keys map[uint32][]byte, accept, again bool) error {
	c, err := n.startContour(m, keys, nil, accept)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if again && keys[m.Epoch] != nil {
		if err := c.renew(); err != nil {
			c.end()
			c.closed = true
			return errors.Join(err, c.j.close(), os.RemoveAll(c.dir))
		}
	}
	n.mu.Lock()
	n.contours[c.id] = c
	n.mu.Unlock()
	n.tellPassport(c)
	n.notify(c.id)
	return nil
}

// Leave removes a contour from this device together with its journal. The
// others see the device as gone until its keeper expels it.
func (n *Node) Leave(contour string) error {
	c, err := n.contour(contour)
	if err != nil {
		return err
	}
	c.mu.Lock()
	needed := c.m.Keeper == n.id && len(c.m.Active) > 1
	last, _ := parseEntry(c.m.book[len(c.m.book)-1])
	unheard := last.Op == "keeper" && last.By == n.id && c.mark.Told < last.Rev
	c.mu.Unlock()
	if needed {
		return errors.New("plexus: only this device lets others in and removes them. Make another device the keeper first, or remove the others")
	}
	if unheard && !n.linked(contour) {
		return errors.New("plexus: no other device is connected now, so none would hear who the new keeper is")
	}
	n.mu.Lock()
	delete(n.contours, contour)
	delete(n.seen, contour)
	for _, l := range n.links {
		if l.has[contour] {
			l.send(message{T: "bye", Contour: contour})
		}
		delete(l.has, contour)
	}
	n.mu.Unlock()
	c.end()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	// The mark stays: should this device or an old copy of the folder come
	// back, it is known how much there was.
	return errors.Join(c.j.close(), os.RemoveAll(c.dir))
}

// linked reports whether a member is connected directly.
func (n *Node) linked(contour string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, l := range n.links {
		if l.has[contour] && l.alive() {
			return true
		}
	}
	return false
}

// Invite returns the text that lets one device ask for admission. Only the
// keeper can invite: it alone changes the membership.
func (n *Node) Invite(contour string, addrs []string) (string, time.Time, error) {
	c, err := n.contour(contour)
	if err != nil {
		return "", time.Time{}, err
	}
	c.mu.Lock()
	keeper, name := c.m.Keeper, c.m.Name
	who := c.m.Active[keeper].Name
	c.mu.Unlock()
	if keeper != n.id {
		return "", time.Time{}, errors.New("plexus: invitations are made on " + who)
	}
	if addrs = cleanAddresses(addrs); len(addrs) == 0 {
		return "", time.Time{}, errors.New("plexus: the new device needs an address of this one")
	}
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		return "", time.Time{}, err
	}
	expires := time.Now().Add(inviteTTL)
	in := invite{contour, secret, expires.UnixMilli()}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.dropInvites(nil)
	if len(n.state.Invites) >= maxInvites {
		return "", time.Time{}, errors.New("plexus: too many open invitations")
	}
	n.state.Invites = append(n.state.Invites, in)
	if err := n.saveState(); err != nil {
		return "", time.Time{}, err
	}
	raw, err := json.Marshal(inviteText{in, name, n.id, addrs})
	return invitePrefix + b64.EncodeToString(raw), expires, err
}

// dropInvites forgets expired invitations and the given one.
func (n *Node) dropInvites(used []byte) {
	now := time.Now().UnixMilli()
	n.state.Invites = slices.DeleteFunc(n.state.Invites, func(i invite) bool { return i.Expires < now || used != nil && hmac.Equal(i.Secret, used) })
}

func joinProof(secret, binding []byte, contour string, from, to NodeID) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("plexus.join.v1\n" + contour + "\n" + string(from) + "\n" + string(to) + "\n"))
	mac.Write(binding)
	return mac.Sum(nil)
}

// askedToJoin shows a new device to the person at this one.
func (n *Node) askedToJoin(l *link, r *joinRequest) {
	if r == nil {
		return
	}
	refuse := func(text string) { l.send(message{T: "refused", Contour: r.Contour, Req: r.ID, Text: text}) }
	if len(r.ID) > 64 || validName(r.Name) != nil || len(r.Box) != 32 || len(r.System) > maxNameBytes {
		refuse("The request is malformed.")
		return
	}
	c, err := n.contour(r.Contour)
	if err != nil {
		refuse("The invitation is not valid.")
		return
	}
	c.mu.Lock()
	member, inside := c.m.Active[l.peer]
	book := slices.Clone(c.m.book)
	c.mu.Unlock()
	if inside && hmac.Equal(member.Box, r.Box) {
		l.send(message{T: "joined", Contour: c.id, Req: r.ID, Docs: book}) // the answer got lost last time
		return
	}
	n.mu.Lock()
	n.dropInvites(nil)
	var secret []byte
	var expires int64
	for _, i := range n.state.Invites {
		if i.Contour == r.Contour && hmac.Equal(r.Proof, joinProof(i.Secret, l.binding(), r.Contour, l.peer, n.id)) {
			secret, expires = i.Secret, i.Expires
		}
	}
	if secret == nil {
		n.mu.Unlock()
		refuse("The invitation is not valid any more.")
		return
	}
	for id, old := range n.requests {
		if hmac.Equal(old.secret, secret) {
			delete(n.requests, id) // one invitation, one waiting device: the last to prove it
		}
	}
	p := &joinPending{JoinRequest: JoinRequest{ID: randomID("j"), Contour: c.id, Node: l.peer, Name: r.Name, System: r.System,
		Code: PairingCode(n.id, l.peer, l.binding()), At: time.Now().UnixMilli()}, box: r.Box, secret: secret, expires: expires, link: l, asked: r.ID}
	n.requests[p.ID] = p
	n.mu.Unlock()
	p.answer(message{T: "code"})
	n.notify(c.id)
}

func (n *Node) admitting(l *link) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, p := range n.requests {
		if p.link == l {
			return true
		}
	}
	return false
}

// JoinRequests lists the devices waiting to be let in.
func (n *Node) JoinRequests() []JoinRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := []JoinRequest{}
	for id, p := range n.requests {
		if !p.link.alive() || p.expires < time.Now().UnixMilli() {
			delete(n.requests, id) // the new device has stopped waiting too
			continue
		}
		out = append(out, p.JoinRequest)
	}
	slices.SortFunc(out, func(a, b JoinRequest) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Admit lets a waiting device in after a person compared the codes. history
// also gives it the keys of everything written before.
func (n *Node) Admit(id string, rights []string, history bool) error {
	n.mu.Lock()
	p := n.requests[id]
	n.mu.Unlock()
	if p == nil || p.expires < time.Now().UnixMilli() {
		return errors.New("plexus: the request is gone; make a new invitation")
	}
	c, err := n.contour(p.Contour)
	if err != nil {
		return err
	}
	if err := validRights(rights); err != nil {
		return err
	}
	if err := c.admit(Member{ID: p.Node, Name: p.Name, Box: p.box, Rights: rights}, history); err != nil {
		return err
	}
	n.mu.Lock()
	delete(n.requests, id)
	n.dropInvites(p.secret)
	err = n.saveState()
	n.mu.Unlock()
	c.mu.Lock()
	book := slices.Clone(c.m.book)
	c.mu.Unlock()
	p.answer(message{T: "joined", Docs: book})
	return err
}

// Refuse turns a waiting device away and burns its invitation.
func (n *Node) Refuse(id string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.requests[id]
	if p == nil {
		return nil
	}
	delete(n.requests, id)
	n.dropInvites(p.secret)
	p.answer(message{T: "refused", Text: "Refused by a person on the other device."})
	return n.saveState()
}

// Join asks for admission in the background; watch Joining for the code and
// the outcome. With accept the members that may give orders act on this device
// from then on; Accept changes it later.
func (n *Node) Join(text, device, system string, accept bool) (string, error) {
	raw, err := b64.DecodeString(strings.TrimPrefix(strings.TrimSpace(text), invitePrefix))
	var in inviteText
	if err != nil || json.Unmarshal(raw, &in) != nil || len(in.Secret) == 0 || len(cleanAddresses(in.Addrs)) == 0 {
		return "", errors.New("plexus: this is not an invitation")
	}
	if _, err := in.Keeper.Key(); err != nil {
		return "", err
	}
	if err := validName(device); err != nil {
		return "", err
	}
	if _, err := n.contour(in.Contour); err == nil {
		return "", errors.New("plexus: this device is already in that contour")
	}
	// Whether it has expired is for the keeper to say: the clocks may differ.
	ctx, cancel := context.WithTimeout(n.ctx, inviteTTL)
	n.mu.Lock()
	if old := n.joins[in.Contour]; old != nil {
		old.cancel()
	}
	a := &joinAttempt{JoinState{Contour: in.Contour, Name: in.Name, State: "connecting"}, accept, cancel}
	n.joins[in.Contour] = a
	n.mu.Unlock()
	n.wg.Go(func() {
		defer cancel()
		for {
			done, err := n.tryJoin(ctx, a, in, device, system)
			if done {
				return
			}
			n.setJoin(a, "connecting", "", err)
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
				n.setJoin(a, "failed", "", errors.New("nobody let this device in before the invitation expired"))
				return
			}
		}
	})
	return in.Contour, nil
}

func (n *Node) setJoin(a *joinAttempt, state, code string, err error) {
	n.mu.Lock()
	a.State, a.Code, a.Error = state, code, ""
	if err != nil {
		a.Error = err.Error()
	}
	n.mu.Unlock()
	n.notify("")
}

func (n *Node) tryJoin(ctx context.Context, a *joinAttempt, in inviteText, device, system string) (bool, error) {
	n.mu.Lock()
	l := n.links[in.Keeper]
	n.mu.Unlock()
	var err error
	if l == nil || !l.alive() {
		l = nil
		for _, addr := range cleanAddresses(in.Addrs) {
			if l, err = n.connect(ctx, addr, in.Keeper); err == nil {
				break
			}
		}
	}
	if err != nil {
		return false, err
	}
	l.free.Store(true) // the answer holds the whole membership
	id := randomID("j")
	answers, done := l.expectJoin(id)
	defer done()
	l.send(message{T: "join", Join: &joinRequest{ID: id, Contour: in.Contour, Proof: joinProof(in.Secret, l.binding(), in.Contour, n.id, in.Keeper),
		Name: device, Box: n.box.PublicKey().Bytes(), System: system}})
	for {
		select {
		case m := <-answers:
			switch m.T {
			case "code":
				n.setJoin(a, "waiting", PairingCode(n.id, in.Keeper, l.binding()), nil)
			case "refused":
				n.setJoin(a, "refused", "", errors.New(m.Text))
				return true, nil
			case "joined":
				if err := n.joined(in, m.Docs, a.accept); err != nil {
					n.setJoin(a, "failed", "", err)
					return true, err
				}
				if l.addr != "" {
					_ = n.AddLink(l.addr)
					n.mu.Lock()
					n.remember(l.addr, l.peer)
					n.mu.Unlock()
				}
				n.setJoin(a, "joined", "", nil)
				if c, err := n.contour(in.Contour); err == nil {
					c.mu.Lock()
					c.greetAll()
					c.mu.Unlock()
				}
				return true, nil
			}
		case <-l.closed:
			return false, errors.New("the connection was lost")
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// joined checks the book the keeper sent and enters the contour.
func (n *Node) joined(in inviteText, docs []signed, accept bool) error {
	m, err := readBook(docs)
	if err != nil {
		return err
	}
	if m.ID != in.Contour {
		return errors.New("plexus: the invitation was for another contour")
	}
	keys, admissions, last := map[uint32][]byte{}, 0, int64(0)
	for _, doc := range docs {
		e, _ := parseEntry(doc)
		maps.Copy(keys, n.keysFor(m.ID, e))
		if (e.Op == "admit" || e.Op == "found") && e.Member.ID == n.id {
			admissions, last = admissions+1, e.At
		}
	}
	me, ok := m.Active[n.id]
	if !ok {
		return errors.New("plexus: the membership does not contain this device")
	}
	if me.Can(RightRead) && keys[m.Epoch] == nil {
		return errors.New("plexus: the contour key did not arrive")
	}
	// Something may be left from an earlier stay in the same contour.
	if err := os.RemoveAll(filepath.Join(n.o.Dir, m.ID)); err != nil {
		return err
	}
	_, err = os.Stat(n.markPath(m.ID))
	return n.enter(m, keys, accept, err == nil || admissions > 1 || time.Since(time.UnixMilli(last)) > inviteTTL)
}

// Joining lists the admissions this device asked for since it started.
func (n *Node) Joining() []JoinState {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := []JoinState{}
	for _, a := range n.joins {
		out = append(out, a.JoinState)
	}
	slices.SortFunc(out, func(a, b JoinState) int { return strings.Compare(a.Contour, b.Contour) })
	return out
}

// CancelJoin stops asking and forgets the attempt.
func (n *Node) CancelJoin(contour string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if a := n.joins[contour]; a != nil {
		a.cancel()
		delete(n.joins, contour)
	}
}
