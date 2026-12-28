// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// testNet is a network in memory whose paths can be cut.
type testNet struct {
	mu     sync.Mutex
	ports  map[string]*testPort
	cut    map[[2]string]bool
	slow   map[[2]string]time.Duration // for every 4 KB
	conns  map[*testConn]bool
	dialed int
}

type testPort struct {
	net  *testNet
	name string
	in   chan net.Conn
	done chan struct{}
	once sync.Once
}

type testConn struct {
	net.Conn
	net  *testNet
	a, b string
	peer string
}

func (c *testConn) RemoteAddr() net.Addr {
	sum := sha256.Sum256([]byte(c.peer))
	return &net.TCPAddr{IP: net.IPv4(10, sum[0], sum[1], sum[2]), Port: 1}
}

func (c *testConn) Read(p []byte) (int, error) {
	c.net.mu.Lock()
	wait := c.net.slow[pair(c.a, c.b)]
	c.net.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
		p = p[:min(len(p), 4<<10)]
	}
	return c.Conn.Read(p)
}

func newTestNet() *testNet {
	return &testNet{ports: map[string]*testPort{}, cut: map[[2]string]bool{}, slow: map[[2]string]time.Duration{}, conns: map[*testConn]bool{}}
}

func (p *testPort) Accept() (net.Conn, error) {
	select {
	case c := <-p.in:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p *testPort) Close() error {
	p.once.Do(func() {
		close(p.done)
		p.net.mu.Lock()
		if p.net.ports[p.name] == p {
			delete(p.net.ports, p.name)
		}
		p.net.mu.Unlock()
	})
	return nil
}

func (p *testPort) Addr() net.Addr { return &net.TCPAddr{} }

func (n *testNet) listen(name string) net.Listener {
	p := &testPort{net: n, name: name, in: make(chan net.Conn), done: make(chan struct{})}
	n.mu.Lock()
	n.ports[name] = p
	n.mu.Unlock()
	return p
}

func pair(a, b string) [2]string {
	if b < a {
		a, b = b, a
	}
	return [2]string{a, b}
}

func (n *testNet) dial(from string) func(context.Context, string) (net.Conn, error) {
	return func(ctx context.Context, addr string) (net.Conn, error) {
		to, _, _ := net.SplitHostPort(addr)
		n.mu.Lock()
		p, cut := n.ports[to], n.cut[pair(from, to)]
		n.dialed++
		n.mu.Unlock()
		if p == nil || cut {
			return nil, errors.New("no route to " + to)
		}
		a, b := net.Pipe()
		ca, cb := &testConn{a, n, from, to, to}, &testConn{b, n, from, to, from}
		select {
		case p.in <- cb:
		case <-p.done:
			return nil, errors.New("connection refused")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		n.mu.Lock()
		n.conns[ca] = true
		n.mu.Unlock()
		return ca, nil
	}
}

func (c *testConn) Close() error {
	c.net.mu.Lock()
	delete(c.net.conns, c)
	c.net.mu.Unlock()
	return c.Conn.Close()
}

// set cuts or restores the path between two devices.
func (n *testNet) set(a, b string, up bool) {
	n.mu.Lock()
	n.cut[pair(a, b)] = !up
	var broken []*testConn
	for c := range n.conns {
		if !up && pair(c.a, c.b) == pair(a, b) {
			broken = append(broken, c)
		}
	}
	n.mu.Unlock()
	for _, c := range broken {
		_ = c.Close()
	}
}

// world is what the devices act on and what the outside has received.
type world struct {
	mu      sync.Mutex
	outside map[string]int // messages sent, by content
}

// testHost is one device: a disk with lists, a mailbox to the outside and a
// model that can be switched off.
type testHost struct {
	w      *world
	mu     sync.Mutex
	disk   map[string][]string
	think  bool
	carry  func(ctx context.Context, r *Run)
	exec   func(call Call) *Outcome // overrides an action
	before func(call Call)          // when the device looks whether it is already so
	slow   time.Duration
	infer  func(context.Context, json.RawMessage, func(string)) (json.RawMessage, error)
	blobs  map[string][]byte
	ran    []Caller
	asked  int

	changed atomic.Pointer[func()] // told whenever the node reports a change
}

type toolArgs struct {
	Res  string `json:"res,omitempty"`
	Item string `json:"item,omitempty"`
}

func callOf(tool, res, item string) Call {
	raw, _ := json.Marshal(toolArgs{res, item})
	return Call{Tool: tool, Args: raw}
}

func (h *testHost) args(call Call) toolArgs {
	var a toolArgs
	_ = json.Unmarshal(call.Args, &a)
	return a
}

func (h *testHost) Plan(_ NodeID, call Call) (string, []string, error) {
	a := h.args(call)
	switch call.Tool {
	case "get":
		return EffectRead, []string{a.Res}, nil
	case "add":
		return EffectWrite, []string{a.Res}, nil
	case "wipe":
		return EffectDestructive, []string{a.Res}, nil
	case "send":
		return EffectWrite, nil, nil
	case "order": // an outside effect on one shared thing
		return EffectWrite, []string{"shop:" + a.Res}, nil
	}
	return "", nil, fmt.Errorf("no such tool %q", call.Tool)
}

func (h *testHost) Look(_ context.Context, resource string) string {
	if len(resource) > 5 && resource[:5] == "shop:" {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return digestOf(h.disk[resource])
}

func digestOf(list []string) string {
	sum := sha256.Sum256(fmt.Append(nil, list))
	return hex.EncodeToString(sum[:8])
}

func (h *testHost) Done(_ context.Context, call Call) int {
	h.mu.Lock()
	before := h.before
	h.mu.Unlock()
	if before != nil {
		before(call)
	}
	a := h.args(call)
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Tool {
	case "add":
		if slices.Contains(h.disk[a.Res], a.Item) {
			return Happened
		}
		return NotHappened
	case "wipe":
		if len(h.disk[a.Res]) == 0 {
			return Happened
		}
		return NotHappened
	}
	return CannotTell
}

func (h *testHost) Execute(_ context.Context, by Caller, call Call) Outcome {
	a := h.args(call)
	if h.slow > 0 {
		time.Sleep(h.slow)
	}
	h.mu.Lock()
	h.ran = append(h.ran, by)
	over := h.exec
	h.mu.Unlock()
	if over != nil {
		if out := over(call); out != nil {
			return *out
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Tool {
	case "get":
		raw, _ := json.Marshal(h.disk[a.Res])
		return Outcome{Result: raw}
	case "add":
		h.disk[a.Res] = append(h.disk[a.Res], a.Item)
	case "wipe":
		delete(h.disk, a.Res)
	case "send", "order":
		h.w.mu.Lock()
		h.w.outside[a.Res+"/"+a.Item]++
		h.w.mu.Unlock()
	}
	return Outcome{Result: json.RawMessage(`{"ok":true}`)}
}

func (h *testHost) CanCarry(Task) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.think
}

func (h *testHost) Carry(ctx context.Context, r *Run) {
	h.mu.Lock()
	carry := h.carry
	h.mu.Unlock()
	if carry != nil {
		carry(ctx, r)
		return
	}
	<-ctx.Done()
}

func (h *testHost) Infer(ctx context.Context, _ Caller, request json.RawMessage, emit func(string)) (json.RawMessage, error) {
	h.mu.Lock()
	h.asked++
	infer := h.infer
	h.mu.Unlock()
	if infer == nil {
		return nil, errors.New("no model here")
	}
	return infer(ctx, request, emit)
}

type memBlob struct{ *bytes.Reader }

func (memBlob) Close() error { return nil }

func (h *testHost) Blob(_ context.Context, _ Caller, name string) (Blob, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data, ok := h.blobs[name]
	if !ok {
		return nil, errors.New("no such content")
	}
	return memBlob{bytes.NewReader(data)}, nil
}

func (h *testHost) Changed(string) {
	if f := h.changed.Load(); f != nil {
		(*f)()
	}
}

// set changes the disk past the contour.
func (h *testHost) set(res string, lines ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disk[res] = lines
}

// override replaces what the tools do, watch hears of every action before it starts.
func (h *testHost) override(exec func(Call) *Outcome) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.exec = exec
}

func (h *testHost) watch(before func(Call)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.before = before
}

func (h *testHost) list(res string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.disk[res])
}

// device is a node with its host, disk folder and network name.
type device struct {
	t    *testing.T
	f    *fixture
	net  *testNet
	name string
	dir  string
	key  ed25519.PrivateKey
	host *testHost
	opts func(*Options)
	*Node
	dead atomic.Bool // the power is off
	full atomic.Bool // the disk takes nothing
}

type fixture struct {
	t *testing.T
	*world
	net     *testNet
	devices []*device
	contour string
	quiet   bool
	raw     []*link
}

func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, world: &world{outside: map[string]int{}}, net: newTestNet()}
}

func (f *fixture) device(name string, opts ...func(*Options)) *device {
	seed := sha256.Sum256([]byte(name))
	d := &device{t: f.t, f: f, net: f.net, name: name, dir: filepath.Join(f.t.TempDir(), name), key: ed25519.NewKeyFromSeed(seed[:]),
		host: &testHost{w: f.world, disk: map[string][]string{}, think: true, blobs: map[string][]byte{}}}
	d.opts = func(o *Options) {
		for _, set := range opts {
			set(o)
		}
	}
	d.start()
	f.devices = append(f.devices, d)
	return d
}

const patience = 10 * time.Second

func (d *device) start() {
	d.t.Helper()
	d.dead.Store(false)
	o := Options{Log: func(format string, args ...any) {
		if d.f.quiet {
			return
		}
		d.t.Logf("%s %s: "+format, append([]any{time.Now().Format("04:05.000"), d.name}, args...)...)
	}, Dir: d.dir, MarkDir: d.dir + "-marks", Signer: NewSigner(d.key), Host: d.host, Dial: d.net.dial(d.name),
		Addresses: func() []string { return []string{d.name + ":1"} }, Beat: 2 * time.Second, Patience: patience, Stagger: 2 * time.Second,
		fail: func() error {
			if d.dead.Load() {
				return errors.New("power is off")
			}
			if d.full.Load() {
				return errors.New("no space left on device")
			}
			return nil
		}}
	d.opts(&o)
	n, err := New(o)
	if err != nil {
		d.t.Fatalf("%s: %v", d.name, err)
	}
	d.Node = n
	if err := n.Serve(d.net.listen(d.name)); err != nil {
		d.t.Fatal(err)
	}
}

func (d *device) stop() { d.Node.Close() }

// crash stops the device so that nothing more reaches its disk.
func (d *device) crash() {
	d.dead.Store(true)
	d.Node.Close()
}

func (d *device) snapshot() string {
	dir := filepath.Join(d.t.TempDir(), "copy")
	if err := os.CopyFS(dir, os.DirFS(d.dir)); err != nil {
		d.t.Fatal(err)
	}
	return dir
}

func (d *device) restore(copy string) {
	if err := errors.Join(os.RemoveAll(d.dir), os.CopyFS(d.dir, os.DirFS(copy))); err != nil {
		d.t.Fatal(err)
	}
}

// join builds a contour of the given devices, all connected to the first one.
func (f *fixture) join(first *device, rest ...*device) string {
	f.t.Helper()
	id, err := first.Found("Home", first.name)
	if err != nil {
		f.t.Fatal(err)
	}
	f.contour = id
	for _, d := range rest {
		f.admit(first, d, AllRights)
	}
	return id
}

func (f *fixture) admit(keeper, d *device, rights []string) {
	f.t.Helper()
	f.admitAs(keeper, d, rights, true)
}

func (f *fixture) admitAs(keeper, d *device, rights []string, history bool) {
	f.t.Helper()
	text, _, err := keeper.Invite(f.contour, []string{keeper.name + ":1"})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := d.Join(text, d.name, "test", true); err != nil {
		f.t.Fatal(err)
	}
	f.eventually("the request of "+d.name, func() bool { return len(keeper.JoinRequests()) == 1 })
	r := keeper.JoinRequests()[0]
	f.eventually("the code on "+d.name, func() bool { return d.joinState(f.contour).Code == r.Code })
	if err := keeper.Admit(r.ID, rights, history); err != nil {
		f.t.Fatal(err)
	}
	f.eventually(d.name+" inside", func() bool { return d.joinState(f.contour).State == "joined" })
}

func (d *device) joinState(contour string) JoinState {
	for _, s := range d.Joining() {
		if s.Contour == contour {
			return s
		}
	}
	return JoinState{}
}

// eventually lets virtual time pass until a condition holds.
func (f *fixture) eventually(what string, ok func() bool) {
	f.t.Helper()
	f.within(2*time.Minute, what, ok)
}

func (f *fixture) within(limit time.Duration, what string, ok func() bool) {
	f.t.Helper()
	for end := time.Now().Add(limit); ; time.Sleep(250 * time.Millisecond) {
		synctest.Wait()
		if ok() {
			return
		}
		if time.Now().After(end) {
			f.t.Fatalf("timed out: %s\n%s", what, f.dump())
		}
	}
}

func (f *fixture) dump() string {
	var out bytes.Buffer
	for _, d := range f.devices {
		o, err := d.Overview(f.contour)
		fmt.Fprintf(&out, "%s (%s): err=%v behind=%d tasks=%d open=%d links=%+v joining=%+v\n", d.name, d.ID().Short(), err, o.Behind, len(o.Tasks), len(o.Open), d.Links(), d.Joining())
		for _, i := range o.Open {
			fmt.Fprintf(&out, "  open %s %s %s owner=%s started=%v %+v\n", i.ID, i.Effect, i.State, i.Owner.Short(), i.Started, i.Receipt)
		}
		for _, t := range o.Tasks {
			fmt.Fprintf(&out, "  task %s %q %s holder=%s epoch=%d steps=%d\n", t.ID, t.Title, t.State, t.Holder.Short(), t.Epoch, t.Steps)
		}
	}
	return out.String()
}

func (f *fixture) close() {
	for _, l := range f.raw {
		l.close("the test is over")
	}
	if len(f.raw) > 0 {
		time.Sleep(5 * time.Second)
	}
	for _, d := range f.devices {
		if !d.dead.Load() {
			d.stop()
		}
	}
}

// inBubble runs a test on the virtual clock.
func inBubble(t *testing.T, run func(t *testing.T, f *fixture)) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t)
		defer func() {
			if t.Failed() {
				t.Log(f.dump())
			}
			f.close()
		}()
		run(t, f)
	})
}

func (f *fixture) order(from, to *device, call Call) IntentState {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	i, err := from.Order(ctx, f.contour, Action{Node: to.ID(), Call: call}, true)
	if err != nil {
		f.t.Fatal(err)
	}
	return i
}

func wantState(t *testing.T, i IntentState, state string) {
	t.Helper()
	if i.State != state {
		t.Fatalf("state %s, want %s: %+v", i.State, state, i.Receipt)
	}
}

// picture is everything two devices must agree on after they talked.
func (d *device) picture(contour string) string {
	c, err := d.Node.contour(contour)
	if err != nil {
		return err.Error()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.v.String()
}

func (v *view) String() string {
	var out bytes.Buffer
	for _, id := range slices.Sorted(maps.Keys(v.tasks)) {
		t := v.tasks[id]
		fmt.Fprintf(&out, "task %s %v %+v steps %d finish %+v orders %d\n", id, t.known, t.claims, len(t.steps), t.finishes, len(t.intents))
		for _, s := range t.steps {
			fmt.Fprintf(&out, "  step %d.%d %s %s\n", s.Epoch, s.N, s.By.Short(), s.Text)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(v.intents)) {
		i := v.intents[id]
		a := i.answer()
		fmt.Fprintf(&out, "order %s %v %s started=%v %+v recalled=%v approved=%v seen=%v unseen=%v\n", id, i.known, i.state(), a.started, a.receipt, i.recalled(), i.approved, i.seen, i.unseen)
	}
	for _, key := range slices.Sorted(maps.Keys(v.chains)) {
		c := v.chains[key]
		fmt.Fprintf(&out, "chain %q %+v ahead %d\n", key, c.head, len(c.ahead))
		for _, step := range c.log {
			fmt.Fprintf(&out, "  change %+v\n", step)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(v.gens)) {
		fmt.Fprintf(&out, "gen %s %d\n", id.Short(), v.gens[id])
	}
	for _, id := range slices.Sorted(maps.Keys(v.passports)) {
		fmt.Fprintf(&out, "passport %s %+v\n", id.Short(), v.passports[id].value)
	}
	for _, id := range slices.Sorted(maps.Keys(v.addrs)) {
		fmt.Fprintf(&out, "addresses %s %+v\n", id.Short(), v.addrs[id].value)
	}
	for _, id := range slices.Sorted(maps.Keys(v.faults)) {
		fmt.Fprintf(&out, "faults %s %+v\n", id.Short(), v.faultsOf(id))
	}
	return out.String()
}

func (f *fixture) agree() {
	f.t.Helper()
	f.agreeOn(f.devices...)
}

func (f *fixture) agreeOn(list ...*device) {
	f.t.Helper()
	f.eventually("all devices show the same picture", func() bool {
		first := list[0].picture(f.contour)
		for _, d := range list[1:] {
			if d.picture(f.contour) != first {
				return false
			}
		}
		return true
	})
}

// differences names what two devices do not agree about, or what is still open.
func (f *fixture) differences() string {
	var out bytes.Buffer
	first := strings.Split(f.devices[0].picture(f.contour), "\n")
	for _, d := range f.devices {
		o, err := d.Overview(f.contour)
		rev, head, names := d.bookOf(f.contour)
		fmt.Fprintf(&out, "%s: err=%v behind=%d list %d %s %s member %v join %+v\n", d.name, err, o.Behind, rev, head, names, o.Member, d.joinState(f.contour))
		for _, i := range o.Open {
			fmt.Fprintf(&out, "  open %s %s %s owner=%s started=%v %+v\n", i.ID, i.Effect, i.State, i.Owner.Short(), i.Started, i.Receipt)
		}
		for _, t := range o.Tasks {
			if t.State != TaskDone {
				fmt.Fprintf(&out, "  task %s %s holder=%s epoch=%d\n", t.ID, t.State, t.Holder.Short(), t.Epoch)
			}
		}
		lines := strings.Split(d.picture(f.contour), "\n")
		for _, line := range lines {
			if !slices.Contains(first, line) {
				fmt.Fprintf(&out, "  only %s: %s\n", d.name, line)
			}
		}
		for _, line := range first {
			if !slices.Contains(lines, line) {
				fmt.Fprintf(&out, "  only %s: %s\n", f.devices[0].name, line)
			}
		}
		c, err := d.Node.contour(f.contour)
		if err != nil {
			continue
		}
		c.mu.Lock()
		for id, n := range c.j.heads() {
			fmt.Fprintf(&out, "  feed %s %s %d\n", id.Author.Short(), id.Launch, n)
		}
		fmt.Fprintf(&out, "  own %s owed %d unpaid %q greeted %v ago, now asking %d, asked %d\n", c.own.Launch, len(c.owed), c.unpaid, time.Since(c.greeted), len(c.asking), len(c.asked))
		d.Node.mu.Lock()
		for id, l := range d.Node.links {
			fmt.Fprintf(&out, "  link %s alive %v dialed %v free %v has %v offers %d\n", id.Short(), l.alive(), l.dialed, l.free.Load(), l.has[c.id], len(c.offers[l]))
			for feed, n := range c.offers[l] {
				if have := c.j.length(feed); have != n {
					fmt.Fprintf(&out, "    it offers %s %s %d, here %d\n", feed.Author.Short(), feed.Launch, n, have)
				}
			}
		}
		for _, l := range d.Node.dials {
			fmt.Fprintf(&out, "  dial %+v\n", *l)
		}
		d.Node.mu.Unlock()
		c.mu.Unlock()
	}
	return out.String()
}

// forge writes a record of a modified device: no checks, any start number.
func (d *device) forge(contour string, start uint64, kind string, data any) {
	d.t.Helper()
	d.forgeAt(contour, start, 0, kind, data)
}

// forgeAt writes it under an older key as well; 0 is the present one.
func (d *device) forgeAt(contour string, start uint64, epoch uint32, kind string, data any) {
	d.t.Helper()
	c, err := d.Node.contour(contour)
	if err != nil {
		d.t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch == 0 {
		epoch = c.m.Epoch
	}
	h := header{V: 1, Contour: c.id, Author: d.ID(), Launch: c.own.Launch, Seq: c.j.length(c.own) + 1, Prev: c.j.last(c.own), Start: start, Epoch: epoch, At: time.Now().UnixMilli()}
	r, err := newRecord(c.n.o.Signer, h, c.keys[epoch], kind, data)
	if err == nil {
		err = errors.Join(c.j.append(h, r), c.j.flush())
	}
	if err != nil {
		d.t.Fatal(err)
	}
	c.project(h, r)
	c.touch()
	c.n.announce(c, c.own)
}
