// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxHops       = 8
	maxServing    = 64
	maxServingOne = 16 // for one member
	packetContext = "plexus.packet.v1"
	packetWindow  = 15 * time.Minute
	blobChunk     = 256 << 10
	blobAhead     = 6
	answerTTL     = time.Hour
	maxAnswers    = 64
)

// packet is one live request or answer. Its content is sealed for the
// receiver and signed by the sender, so nodes in between only pass it on.
type packet struct {
	Doc  signed `json:"doc"`
	Hops int    `json:"hops,omitempty"`
}

type packetHead struct {
	Contour string `json:"c"`
	ID      string `json:"id"`
	From    NodeID `json:"from"`
	To      NodeID `json:"to"`
	Kind    string `json:"kind"`
	Last    bool   `json:"last,omitempty"` // the answer
	Part    bool   `json:"part,omitempty"` // text of the answer while it is being written
	Failed  bool   `json:"failed,omitempty"`
	At      int64  `json:"at"`
	Sum     string `json:"sum"`
}

type packetIn struct {
	head packetHead
	body []byte
}

// calling is a request of this node that has no answer yet.
type calling struct {
	done  chan packetIn
	parts chan []byte
	lost  chan struct{} // the other side knows nothing of the request
}

// ErrOffline means the device does not answer now; nothing was started there
// as far as this device knows.
var ErrOffline = errors.New("plexus: the device is not reachable now")

// ErrGone means the device disappeared after it got the request.
var ErrGone = errors.New("plexus: the device disappeared before it answered")

func (h packetHead) context() string {
	return fmt.Sprintf("%s\n%s\n%s\n%s\n%s\n%t\n%t", h.Contour, h.ID, h.From, h.To, h.Kind, h.Last, h.Part)
}

var errTooLong = errors.New("plexus: the message is too long")

// post seals, signs and sends one packet.
func (n *Node) post(c *contour, h packetHead, plain []byte) error {
	c.mu.Lock()
	member, ok := c.m.Active[h.To]
	c.mu.Unlock()
	if !ok {
		return errNoNode
	}
	h.Contour, h.From, h.At = c.id, n.id, time.Now().UnixMilli()
	if len(plain) > maxPayloadBytes-1024 {
		return errTooLong // the neighbour would cut the link
	}
	sealed, err := sealTo(member.Box, plain, h.context())
	if err != nil {
		return err
	}
	h.Sum = sumOf(sealed)
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	doc, err := signRaw(n.o.Signer, packetContext, raw)
	if err != nil {
		return err
	}
	l := n.route(c.id, h.To)
	if l == nil {
		return ErrOffline
	}
	l.send(message{T: "rpc", Contour: c.id, Packet: &packet{Doc: doc}, payload: sealed})
	return nil
}

func (n *Node) packetFrom(l *link, c *contour, m message) {
	var h packetHead
	if m.Packet == nil || json.Unmarshal(m.Packet.Doc.Raw, &h) != nil || h.Contour != c.id || h.Sum != sumOf(m.payload) {
		return
	}
	c.mu.Lock()
	_, from := c.m.Active[h.From]
	_, to := c.m.Active[h.To]
	c.mu.Unlock()
	if !from || !to || m.Packet.Doc.verify(packetContext, h.From) != nil {
		return
	}
	if h.To != n.id {
		if next := n.route(c.id, h.To); next != nil && next != l && m.Packet.Hops < maxHops {
			m.Packet.Hops++
			next.send(m)
		}
		return
	}
	body, err := openFrom(n.box, m.payload, h.context())
	if err != nil {
		return
	}
	if h.Last || h.Part || h.Kind == "lost" { // for a request of this device that waits: nobody else knows its id
		n.mu.Lock()
		wait := n.calls[h.ID+string(h.From)]
		if h.Last {
			delete(n.calls, h.ID+string(h.From))
		}
		n.mu.Unlock()
		if wait == nil {
			return
		}
		if h.Last {
			wait.done <- packetIn{h, body}
			return
		}
		if h.Kind == "lost" {
			select {
			case wait.lost <- struct{}{}:
			default:
			}
			return
		}
		select {
		case wait.parts <- body:
		default: // only for the eyes: the answer comes whole at the end
		}
		return
	}
	if d := time.Since(time.UnixMilli(h.At)); d > packetWindow || d < -packetWindow {
		// Perhaps somebody plays an old request again.
		_ = n.post(c, packetHead{ID: h.ID, To: h.From, Kind: h.Kind, Last: true, Failed: true}, []byte("The clocks of the two devices differ by more than 15 minutes."))
		return
	}
	n.answer(c, h, body)
}

// answer serves one request in its own goroutine.
func (n *Node) answer(c *contour, h packetHead, body []byte) {
	key := h.ID + string(h.From)
	if h.Kind == "cancel" {
		n.mu.Lock()
		if stop := n.serving[key]; stop != nil {
			stop()
		}
		n.mu.Unlock()
		return
	}
	if h.Kind == "still" {
		n.mu.Lock()
		busy := n.serving[key] != nil
		n.mu.Unlock()
		if !busy {
			_ = n.post(c, packetHead{ID: h.ID, To: h.From, Kind: "lost"}, nil)
		}
		return
	}
	ctx, cancel := context.WithCancel(n.ctx)
	n.mu.Lock()
	mine := 0
	for other := range n.serving {
		if strings.HasSuffix(other, string(h.From)) {
			mine++
		}
	}
	if n.serving[key] != nil || len(n.serving) >= maxServing || mine >= maxServingOne {
		busy := n.serving[key] == nil
		n.mu.Unlock()
		cancel()
		if busy {
			_ = n.post(c, packetHead{ID: h.ID, To: h.From, Kind: h.Kind, Last: true, Failed: true}, []byte("The device is busy with other requests."))
		}
		return
	}
	n.serving[key] = cancel
	n.mu.Unlock()
	n.wg.Go(func() {
		defer func() {
			cancel()
			n.mu.Lock()
			delete(n.serving, key)
			n.mu.Unlock()
		}()
		out, err := n.perform(ctx, c, h, body)
		reply := packetHead{ID: h.ID, To: h.From, Kind: h.Kind, Last: true}
		if err != nil {
			reply.Failed, out = true, []byte(err.Error())
		}
		err = n.post(c, reply, out)
		if errors.Is(err, errTooLong) {
			reply.Failed = true
			err = n.post(c, reply, []byte("The answer is too long to be sent."))
		}
		if err != nil && ctx.Err() == nil {
			n.o.Log("plexus: an answer to %s is lost: %v", h.From.Short(), err)
		}
	})
}

type readRequest struct {
	Call  Call   `json:"call"`
	Agent string `json:"agent,omitempty"`
	Task  string `json:"task,omitempty"`
}

type readAnswer struct {
	Result json.RawMessage `json:"result,omitempty"`
	At     []Base          `json:"at,omitempty"`
}

type blobRequest struct {
	Name string `json:"name"`
	Off  int64  `json:"off"`
}

func (n *Node) perform(ctx context.Context, c *contour, h packetHead, body []byte) ([]byte, error) {
	by := Caller{Contour: c.id, Node: h.From}
	switch h.Kind {
	case "read":
		var r readRequest
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, err
		}
		by.Agent, by.Task = r.Agent, r.Task
		result, at, err := c.read(ctx, by, r.Call)
		if err != nil {
			return nil, err
		}
		return json.Marshal(readAnswer{result, at})
	case "mine":
		var has map[string]uint64
		if err := json.Unmarshal(body, &has); err != nil {
			return nil, err
		}
		last := []signed{}
		c.mu.Lock()
		defer c.mu.Unlock()
		for feed, count := range c.j.heads() {
			if feed.Author != h.From || count <= has[feed.Launch] {
				continue
			}
			records, err := c.j.read(feed, count, count, 1)
			if err != nil {
				return nil, err
			}
			for _, r := range records {
				last = append(last, r.Head)
			}
		}
		return json.Marshal(last)
	case "blob":
		var r blobRequest
		if err := json.Unmarshal(body, &r); err != nil {
			return nil, err
		}
		c.mu.Lock()
		allowed := c.can(h.From, RightCommand) || c.can(h.From, RightExecute)
		c.mu.Unlock()
		if !allowed {
			return nil, errors.New("this content is for devices that act in the contour")
		}
		blob, err := n.o.Host.Blob(ctx, by, r.Name)
		if err != nil {
			return nil, err
		}
		defer blob.Close()
		out := make([]byte, 8+blobChunk)
		for k, size := 0, uint64(blob.Size()); k < 8; k++ {
			out[k] = byte(size >> (56 - 8*k))
		}
		count, err := blob.ReadAt(out[8:], r.Off)
		if err != nil && err != io.EOF {
			return nil, err
		}
		return out[:8+count], nil
	case "infer":
		c.mu.Lock()
		allowed := c.can(n.id, RightCompute) && c.can(h.From, RightCommand)
		c.mu.Unlock()
		if !allowed {
			return nil, errors.New("this device does not offer its models in this contour")
		}
		return n.infer(ctx, by, body, func(text []byte) {
			_ = n.post(c, packetHead{ID: h.ID, To: h.From, Kind: h.Kind, Part: true}, text)
		})
	}
	return nil, fmt.Errorf("unknown request %q", h.Kind)
}

// call asks a live node and waits as long as the caller does. It gives up
// only when the node is gone. A break too short for that can still swallow the
// request or its answer, so it asks from time to time whether there is one.
func (n *Node) call(ctx context.Context, c *contour, to NodeID, kind string, request any, part func([]byte)) ([]byte, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	h := packetHead{ID: randomID("r"), To: to, Kind: kind}
	key, wait := h.ID+string(to), &calling{make(chan packetIn, 1), make(chan []byte, 256), make(chan struct{}, 1)}
	n.mu.Lock()
	n.calls[key] = wait
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(n.calls, key)
		n.mu.Unlock()
	}()
	if err := n.post(c, h, body); err != nil {
		return nil, err
	}
	watch, asked := time.NewTicker(n.o.Beat), time.Now()
	defer watch.Stop()
	for {
		select {
		case text := <-wait.parts:
			if part != nil {
				part(text)
			}
		case in := <-wait.done:
			for more := true; more; { // the answer may overtake the last pieces of text
				select {
				case text := <-wait.parts:
					if part != nil {
						part(text)
					}
				default:
					more = false
				}
			}
			if in.head.Failed {
				return nil, errors.New(string(in.body))
			}
			return in.body, nil
		case <-wait.lost:
			_ = n.post(c, h, body)
		case <-watch.C:
			if !n.sees(c.id, to) {
				return nil, ErrGone
			}
			if time.Since(asked) >= n.o.Patience {
				asked = time.Now()
				_ = n.post(c, packetHead{ID: h.ID, To: to, Kind: "still"}, nil)
			}
		case <-ctx.Done():
			_ = n.post(c, packetHead{ID: h.ID, To: to, Kind: "cancel"}, nil)
			return nil, ctx.Err()
		case <-n.ctx.Done():
			return nil, n.ctx.Err()
		}
	}
}

// Read runs a call that changes nothing on a device of the contour.
func (n *Node) Read(ctx context.Context, contour string, a Action) (json.RawMessage, error) {
	c, err := n.contour(contour)
	if err != nil {
		return nil, err
	}
	var answer readAnswer
	if a.Node == n.id {
		answer.Result, answer.At, err = c.read(ctx, Caller{Contour: c.id, Node: n.id, Agent: a.Agent, Task: a.Task}, a.Call)
	} else {
		var raw []byte
		if raw, err = n.call(ctx, c, a.Node, "read", readRequest{a.Call, a.Agent, a.Task}, nil); err == nil {
			err = json.Unmarshal(raw, &answer)
		}
	}
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	seen := c.sight(a.Session)
	for _, b := range answer.At {
		seen[string(a.Node)+b.Resource] = glance{Base: b}
	}
	c.mu.Unlock()
	return answer.Result, nil
}

var errChanged = errors.New("plexus: the content changed while it was copied")

// Fetch copies content of another device of up to limit bytes, going on after
// done bytes. It returns how much there is from the start without a hole.
func (n *Node) Fetch(ctx context.Context, contour string, from NodeID, name string, out io.WriterAt, done, limit int64) (int64, error) {
	c, err := n.contour(contour)
	if err != nil {
		return done, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	piece := func(off int64) ([]byte, int64, error) {
		raw, err := n.call(ctx, c, from, "blob", blobRequest{name, off}, nil)
		if err != nil {
			return nil, 0, err
		}
		if len(raw) < 8 {
			return nil, 0, errors.New("plexus: an empty piece")
		}
		var size uint64
		for _, b := range raw[:8] {
			size = size<<8 | uint64(b)
		}
		return raw[8:], int64(size), nil
	}
	first, size, err := piece(done)
	if err != nil {
		return done, err
	}
	if size < 0 || size > limit {
		return done, fmt.Errorf("plexus: the content has %d bytes, more than the %d allowed", uint64(size), limit)
	}
	if int64(len(first)) > max(0, min(blobChunk, size-done)) {
		return done, errChanged
	}
	type part struct {
		off  int64
		data []byte
		err  error
	}
	parts := make(chan part, blobAhead)
	next, flying := done+int64(len(first)), 0
	if _, err := out.WriteAt(first, done); err != nil {
		return done, err
	}
	got, early := done+int64(len(first)), map[int64]int64{} // pieces beyond a hole: where they start and end
	if len(first) < blobChunk && got < size {
		return got, io.ErrUnexpectedEOF
	}
	for got < size {
		for flying < blobAhead && next < size {
			off := next
			next += blobChunk
			flying++
			n.wg.Go(func() {
				data, now, err := piece(off)
				if err == nil && (now != size || int64(len(data)) != min(blobChunk, size-off)) {
					err = errChanged
				}
				parts <- part{off, data, err}
			})
		}
		p := <-parts
		flying--
		if p.err != nil {
			return got, p.err
		}
		if _, err := out.WriteAt(p.data, p.off); err != nil {
			return got, err
		}
		early[p.off] = p.off + int64(len(p.data))
		for end, ok := early[got]; ok; end, ok = early[got] {
			delete(early, got)
			got = end
		}
	}
	return size, nil
}

// inference is a model answer this node keeps: a repeated question after a
// lost connection is not computed, or paid for, twice.
type inference struct {
	stop   context.CancelFunc
	done   chan struct{}
	at     time.Time
	result json.RawMessage
	err    error
	text   []byte
	grown  chan struct{} // closed and replaced when there is more text
}

const partEvery = 100 * time.Millisecond

// infer passes the text on as (position, text): whoever asks again after a
// lost connection gets it from the start and skips what it has.
func (n *Node) infer(ctx context.Context, by Caller, request []byte, emit func([]byte)) ([]byte, error) {
	key := string(by.Node) + sumOf(request)
	n.mu.Lock()
	for old, i := range n.answers {
		select {
		case <-i.done:
			if time.Since(i.at) > answerTTL {
				delete(n.answers, old)
			}
		default:
		}
	}
	i := n.answers[key]
	if i == nil {
		if len(n.answers) >= maxAnswers && !n.dropAnswer() {
			n.mu.Unlock()
			return nil, errors.New("the device answers too many model requests now")
		}
		// The answer is finished even if the asker is gone: it will ask again.
		// Only its own word stops the model.
		work, stop := context.WithCancel(n.ctx)
		i = &inference{stop: stop, done: make(chan struct{}), grown: make(chan struct{})}
		n.answers[key] = i
		n.wg.Go(func() {
			defer stop()
			result, err := n.o.Host.Infer(work, by, slices.Clone(request), func(text string) {
				n.mu.Lock()
				i.text = append(i.text, text...)
				close(i.grown)
				i.grown = make(chan struct{})
				n.mu.Unlock()
			})
			n.mu.Lock()
			i.result, i.err, i.at = result, err, time.Now()
			if err != nil {
				delete(n.answers, key)
			}
			n.mu.Unlock()
			close(i.done)
		})
	}
	n.mu.Unlock()
	for sent := 0; ; {
		finished := false
		select {
		case <-i.done:
			finished = true // looked at before the text: nothing is added after it
		default:
		}
		n.mu.Lock()
		grown, fresh := i.grown, i.text[sent:]
		n.mu.Unlock()
		if len(fresh) > 0 {
			emit(append(binary.BigEndian.AppendUint64(nil, uint64(sent)), fresh...))
			sent += len(fresh)
			if finished {
				return i.result, i.err
			}
			select {
			case <-time.After(partEvery): // many small pieces travel as one
			case <-i.done:
			case <-ctx.Done():
				i.stop()
				return nil, ctx.Err()
			}
		}
		if finished {
			return i.result, i.err
		}
		select {
		case <-i.done:
		case <-grown:
		case <-ctx.Done():
			i.stop()
			return nil, ctx.Err()
		}
	}
}

// dropAnswer makes room by forgetting the oldest finished answer.
func (n *Node) dropAnswer() bool {
	oldest := ""
	for key, i := range n.answers {
		select {
		case <-i.done:
			if oldest == "" || i.at.Before(n.answers[oldest].at) {
				oldest = key
			}
		default:
		}
	}
	delete(n.answers, oldest)
	return oldest != ""
}

const maxAsks = 8

// askModel asks again while the model still answers if a piece of the text got
// lost: whoever asks gets it from the start.
func (n *Node) askModel(ctx context.Context, c *contour, to NodeID, request json.RawMessage, part func([]byte), hole <-chan struct{}) ([]byte, error) {
	type answer struct {
		raw []byte
		err error
	}
	answers, asked, waiting := make(chan answer, maxAsks), 0, 0
	ask := func() {
		asked, waiting = asked+1, waiting+1
		n.wg.Go(func() {
			raw, err := n.call(ctx, c, to, "infer", request, part)
			answers <- answer{raw, err}
		})
	}
	ask()
	for {
		select {
		case <-hole:
			if waiting == 1 && asked < maxAsks {
				ask()
			}
		case a := <-answers:
			if waiting--; a.err == nil || waiting == 0 {
				return a.raw, a.err
			}
		}
	}
}

// Infer asks a model of another device. If that device disappears for a while
// the question is asked again and the kept answer comes back.
func (n *Node) Infer(ctx context.Context, contour string, to NodeID, request json.RawMessage, emit func(text string)) (json.RawMessage, error) {
	c, err := n.contour(contour)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex
	have, hole := uint64(0), make(chan struct{}, 1)
	part := func(raw []byte) {
		if len(raw) < 8 || emit == nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		at, text := binary.BigEndian.Uint64(raw), raw[8:]
		if at > have { // a break of the connection swallowed what was before it
			select {
			case hole <- struct{}{}:
			default:
			}
		} else if at+uint64(len(text)) > have {
			emit(string(text[have-at:]))
			have = at + uint64(len(text))
		}
	}
	for {
		raw, err := n.askModel(ctx, c, to, request, part, hole)
		if !errors.Is(err, ErrGone) {
			return raw, err
		}
		select {
		case <-time.After(n.o.Patience):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if !n.sees(c.id, to) {
			return nil, ErrGone
		}
	}
}
