// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// roll brings a stopped device back to an old copy, also what is kept apart
// from its folder: it cannot know by itself that something is missing.
func (d *device) roll(t *testing.T, old string) {
	t.Helper()
	d.restore(old)
	if err := os.RemoveAll(d.dir + "-marks"); err != nil {
		t.Fatal(err)
	}
}

func (d *device) heardAgain(contour string, other *device) bool {
	return other.Node.thisStart(d.Node.heardOf(contour, other.ID()))
}

// The orders can come from one neighbour and the answers to them from another
// one, later. Whoever still has them is waited for.
func TestOrderThatComesBeforeItsAnswer(t *testing.T) {
	for _, late := range []time.Duration{0, patience / 2} {
		t.Run(late.String(), func(t *testing.T) {
			inBubble(t, func(t *testing.T, f *fixture) {
				a, b, c := f.device("a"), f.device("b"), f.device("c")
				wordy(b)
				f.join(a, b, c)
				if err := b.AddLink("c:1"); err != nil {
					t.Fatal(err)
				}
				f.eventually("b is connected to c", func() bool { return b.direct(c) })
				f.agree()
				b.stop()
				old := b.snapshot()
				for k := range 10 {
					if _, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", fmt.Sprint(k))}, false); err != nil {
						t.Fatal(err)
					}
				}
				f.agreeOn(a, c)
				f.net.set("a", "c", false)
				f.net.set("b", "c", false)
				b.start()
				f.eventually("all are done", func() bool { o, _ := a.Overview(f.contour); return len(o.Open) == 0 })
				b.stop()
				b.roll(t, old)
				f.net.set("b", "c", true) // c has the orders and does not know that they are done
				if late > 0 {
					f.net.set("a", "b", false)
				}
				b.start()
				time.Sleep(late)
				f.net.set("a", "b", true)
				f.net.set("a", "c", true)
				f.onceEach(10)
			})
		})
	}
}

// The one who has the answers may be known only through somebody else.
func TestOrderThatComesBeforeItsAnswerThroughAnother(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		c, a, b := f.device("c"), f.device("a"), f.device("b")
		wordy(b)
		f.join(c, a, b)
		if err := a.AddLink("b:1"); err != nil {
			t.Fatal(err)
		}
		f.eventually("a is connected to b", func() bool { return a.direct(b) })
		f.agree()
		b.stop()
		old := b.snapshot()
		for k := range 10 {
			if _, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", fmt.Sprint(k))}, false); err != nil {
				t.Fatal(err)
			}
		}
		f.agreeOn(a, c)
		f.net.set("a", "c", false)
		f.net.set("b", "c", false)
		b.start()
		f.eventually("all are done", func() bool { o, _ := a.Overview(f.contour); return len(o.Open) == 0 })
		b.stop()
		b.roll(t, old)
		f.net.set("a", "b", false)
		f.net.set("b", "c", true) // c has the orders and does not know that they are done
		b.start()
		c.full.Store(true) // it can ask and answer for b, but not pass the records on
		time.Sleep(patience / 4)
		f.net.set("a", "c", true)
		time.Sleep(5 * patience)
		if n := f.sent("mail/0"); n != 1 {
			t.Fatalf("b knows that a has its records, and did an order %d times", n)
		}
		c.full.Store(false)
		f.onceEach(10)
	})
}

// A member cannot stop another one by saying that it lost something.
func TestFalseClaimsStopNobody(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		f.agree()
		if err := c.RemoveLink("a:1"); err != nil {
			t.Fatal(err)
		}
		f.eventually("c is away", func() bool { return !a.direct(c) })
		b.stop()
		time.Sleep(2 * patience)
		b.start()
		f.eventually("b is back", func() bool { return b.direct(a) })
		// c, which only a leads to, answers with what b never wrote.
		var asked atomic.Int64
		f.rawLink(c, a, func(l *link, m message) {
			var h packetHead
			if m.T != "rpc" || json.Unmarshal(m.Packet.Doc.Raw, &h) != nil || h.Kind != "mine" || h.Last {
				return
			}
			asked.Add(1)
			own := header{V: 1, Contour: f.contour, Author: c.ID(), Launch: randomID("l"), Seq: 9, Prev: "x"}
			forged := own
			forged.Author = b.ID()
			var claims []signed
			for _, h := range []header{own, forged} {
				raw, _ := json.Marshal(h)
				doc, err := signRaw(c.o.Signer, recordContext, raw)
				if err != nil {
					t.Error(err)
				}
				claims = append(claims, doc)
			}
			answer, _ := json.Marshal(claims)
			cc, _ := c.Node.contour(f.contour)
			reply := packetHead{ID: h.ID, From: c.ID(), To: b.ID(), Contour: f.contour, Kind: h.Kind, Last: true, At: time.Now().UnixMilli()}
			cc.mu.Lock()
			box := cc.m.Active[b.ID()].Box
			cc.mu.Unlock()
			sealed, err := sealTo(box, answer, reply.context())
			if err != nil {
				t.Error(err)
			}
			reply.Sum = sumOf(sealed)
			raw, _ := json.Marshal(reply)
			doc, err := signRaw(c.o.Signer, packetContext, raw)
			if err != nil {
				t.Error(err)
			}
			l.send(message{T: "rpc", Contour: f.contour, Packet: &packet{Doc: doc}, payload: sealed})
		})
		f.eventually("c was asked", func() bool { return asked.Load() > 0 })
		if _, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "1")}, false); err != nil {
			t.Fatal(err)
		}
		f.within(3*time.Second, "b goes on", func() bool { return f.sent("mail/1") == 1 })
		if o, err := b.Overview(f.contour); err != nil || o.Behind != 0 {
			t.Fatalf("b believes that it lost %d records: %v", o.Behind, err)
		}
	})
}

// Also long after its start a device does nothing once a neighbour shows it
// records that it signed and lost. A person can give them up.
func TestLostRecordsStopTheWorkAtAnyTime(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		f.agree()
		order := func(item string) {
			t.Helper()
			if _, err := b.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", item)}, false); err != nil {
				t.Fatal(err)
			}
		}
		behind := func() uint64 {
			o, err := b.Overview(f.contour)
			if err != nil {
				t.Fatal(err)
			}
			return o.Behind
		}
		b.stop()
		old := b.snapshot()
		b.start()
		for k := range 5 {
			order(fmt.Sprint("before", k))
		}
		f.eventually("all are done", func() bool { return f.sent("mail/before4") == 1 })
		f.agree()
		lost := b.ownFeed(f.contour)
		a.stop()
		b.stop()
		b.roll(t, old)
		b.start()
		time.Sleep(2 * patience)
		if behind() != 0 {
			t.Fatal("nobody has told it yet")
		}
		a.start()
		a.damage(f.contour, lost, 1) // so they stay away
		f.eventually("it hears of the loss", func() bool { return behind() > 0 })
		order("new")
		time.Sleep(5 * patience)
		if behind() == 0 || f.sent("mail/new") != 0 {
			t.Fatal("it did not wait for its records")
		}
		if err := b.AcceptLoss(f.contour); err != nil {
			t.Fatal(err)
		}
		for k := range 2 {
			order(fmt.Sprint("after", k))
			f.within(3*time.Second, "what was given up holds up nothing", func() bool { return behind() == 0 && f.sent(fmt.Sprint("mail/after", k)) == 1 })
			time.Sleep(5 * patience) // a goes on showing them
		}
	})
}

// A number without the signature under it proves nothing.
func TestPromiseWithoutASignatureStopsNobody(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		f.agree()
		f.net.set("a", "c", false)
		time.Sleep(2 * patience)
		promise := func(to *device) {
			l := f.rawLink(c, to, func(*link, message) {})
			l.send(message{T: "heads", Contour: f.contour, Heads: map[string]uint64{string(to.ID()) + "/" + randomID("l"): 5, to.ownFeed(f.contour): 1 << 40}})
			time.Sleep(time.Second)
		}
		promise(b)
		if _, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "1")}, false); err != nil {
			t.Fatal(err)
		}
		f.within(3*time.Second, "b goes on", func() bool { return f.sent("mail/1") == 1 })
		c.stop()
		f.net.set("a", "c", true)
		promise(a)
		if err := a.Expel(f.contour, c.ID()); err != nil {
			t.Fatalf("a promise protects c from being expelled: %v", err)
		}
	})
}

// Who stays away holds up only what was ordered before the start.
func TestNewOrderDoesNotWaitForThoseWhoAreAway(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		f.agree()
		b.stop()
		c.stop()
		order := func(by *device, item string) {
			if _, err := by.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", item)}, false); err != nil {
				t.Fatal(err)
			}
		}
		order(a, "old")
		time.Sleep(time.Second)
		b.start()
		start := time.Now()
		f.eventually("a hears b again", func() bool { return a.heardAgain(f.contour, b) })
		order(a, "new")
		order(b, "own")
		f.within(3*time.Second, "both new orders are done", func() bool { return f.sent("mail/new") == 1 && f.sent("mail/own") == 1 })
		if f.sent("mail/old") != 0 {
			t.Fatal("the old order did not wait for c")
		}
		f.eventually("the old one is done without c", func() bool { return f.sent("mail/old") == 1 })
		if waited := time.Since(start); waited < patience || waited > patience+3*time.Second {
			t.Fatalf("it waited %v", waited)
		}

		b.stop()
		order(a, "later")
		time.Sleep(time.Second)
		c.start()
		f.eventually("c is back", func() bool { return a.direct(c) || c.direct(a) })
		b.start()
		start = time.Now()
		f.eventually("the order is done", func() bool { return f.sent("mail/later") == 1 })
		if waited := time.Since(start); waited > patience/2 {
			t.Fatalf("with everyone there it waited %v", waited)
		}
	})
}

// On one resource the old order keeps its place.
func TestNewOrderDoesNotOvertakeAnOldOne(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		f.agree()
		b.stop()
		c.stop()
		order := func(res, item string) IntentState {
			i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("add", res, item)}, false)
			if err != nil {
				t.Fatal(err)
			}
			return i
		}
		old := order("shared", "old")
		time.Sleep(time.Second)
		b.start()
		f.eventually("a hears b again", func() bool { return a.heardAgain(f.contour, b) })
		later, other := order("shared", "new"), order("apart", "new")
		f.within(3*time.Second, "another resource is free", func() bool { return a.stateOf(f.contour, other.ID) == StateOK })
		if len(b.host.list("shared")) != 0 {
			t.Fatalf("overtaken: %v", b.host.list("shared"))
		}
		f.eventually("both are answered", func() bool {
			return a.stateOf(f.contour, old.ID) == StateOK && a.stateOf(f.contour, later.ID) == StateNews
		})
		if got := b.host.list("shared"); len(got) != 1 || got[0] != "old" {
			t.Fatalf("written: %v", got)
		}
	})
}

// A device from an old copy believes that it holds a task which others have
// finished since then.
func TestFormerHolderHearsTheOthersFirst(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		if err := b.AddLink("c:1"); err != nil {
			t.Fatal(err)
		}
		f.eventually("b is connected to c", func() bool { return b.direct(c) })
		think := func(d *device, on bool) { d.host.mu.Lock(); d.host.think = on; d.host.mu.Unlock() }
		think(a, false)
		think(c, false)
		var runs atomic.Int64
		b.host.carry = func(ctx context.Context, _ *Run) { runs.Add(1); <-ctx.Done() }
		a.host.carry = func(_ context.Context, r *Run) { _ = r.Finish(TaskDone, "done") }
		task, err := b.Give(f.contour, Task{Title: "report"})
		if err != nil {
			t.Fatal(err)
		}
		f.eventually("b works on it", func() bool { return runs.Load() == 1 })
		f.agree()
		b.stop()
		old := b.snapshot()
		f.net.set("a", "c", false)
		think(a, true)
		f.eventually("a has done it", func() bool { return f.taskState(a, task.ID).State == TaskDone })
		f.net.set("a", "b", false)
		b.roll(t, old)
		b.start()
		time.Sleep(patience / 2)
		f.net.set("a", "b", true)
		f.eventually("b knows that it is done", func() bool { return f.taskState(b, task.ID).State == TaskDone })
		time.Sleep(5 * time.Minute)
		if runs.Load() != 1 {
			t.Fatalf("b worked on it %d times", runs.Load())
		}
	})
}

// Alone, a device goes on with its task after the same time, and begins a new
// one at once.
func TestTaskGoesOnAfterAStartWithoutTheOthers(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		a.host.think = false
		runs := map[string]*atomic.Int64{"old": {}, "new": {}}
		b.host.carry = func(ctx context.Context, r *Run) { runs[r.Task.Title].Add(1); <-ctx.Done() }
		give := func(title string) {
			if _, err := b.Give(f.contour, Task{Title: title}); err != nil {
				t.Fatal(err)
			}
		}
		give("old")
		f.eventually("b works on it", func() bool { return runs["old"].Load() == 1 })
		a.stop()
		b.stop()
		time.Sleep(time.Second)
		b.start()
		start := time.Now()
		give("new")
		f.within(3*time.Second, "the new task begins", func() bool { return runs["new"].Load() == 1 })
		if runs["old"].Load() != 1 {
			t.Fatal("the old task did not wait for a")
		}
		f.eventually("the old one goes on", func() bool { return runs["old"].Load() == 2 })
		if waited := time.Since(start); waited < patience || waited > patience+3*time.Second {
			t.Fatalf("it waited %v", waited)
		}
	})
}

// A clock that went back does not make an old order look new.
func TestOldOrderStaysOldWhenTheClockGoesBack(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		f.agree()
		c.stop()
		b.Node.mu.Lock()
		b.Node.beat = uint64(time.Now().Add(3 * time.Hour).UnixMilli()) // what a clock three hours ahead gives
		b.Node.mu.Unlock()
		far := func() uint64 { return a.Node.heardOf(f.contour, b.ID()) }
		f.eventually("a hears it", func() bool { return far() > uint64(time.Now().Add(2*time.Hour).UnixMilli()) })
		b.stop()
		i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "1")}, false)
		if err != nil {
			t.Fatal(err)
		}
		if i.Heard != far() {
			t.Fatalf("the order names beat %d, a heard %d", i.Heard, far())
		}
		b.start()
		if b.Node.thisStart(i.Heard) {
			t.Fatal("a beat from the future counts as one of this start")
		}
		f.eventually("a hears b again", func() bool { return a.heardAgain(f.contour, b) })
		if b.Node.thisStart(i.Heard) || f.sent("mail/1") != 0 {
			t.Fatal("the old order looks new")
		}
		if !b.Node.thisStart(b.Node.heardOf(f.contour, b.ID())) {
			t.Fatal("its own orders look old")
		}
		f.eventually("it is done in the end", func() bool { return f.sent("mail/1") == 1 })
	})
}
