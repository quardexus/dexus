// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func (f *fixture) act(from, to *device, session, step string, call Call) IntentState {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	i, err := from.Order(ctx, f.contour, Action{Node: to.ID(), Call: call, Session: session, Step: step}, true)
	if err != nil {
		f.t.Fatal(err)
	}
	return i
}

// numbered gives an order written past the API an id of its author.
func (d *device) numbered(in Intent) Intent {
	in.Nonce = randomID("")
	in.ID = ownedID("i", d.ID(), in.Nonce)
	return in
}

func (f *fixture) sent(what string) int {
	f.world.mu.Lock()
	defer f.world.mu.Unlock()
	return f.outside[what]
}

func TestSameStepIsNotDoneTwice(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		first := f.act(a, b, "", "step-1", callOf("send", "mail", "hello"))
		wantState(t, first, StateOK)
		again := f.act(c, b, "", "step-1", callOf("send", "mail", "hello"))
		wantState(t, again, StateRepeat)
		if again.Receipt.Old != first.ID || string(again.Receipt.Result) != `{"ok":true}` {
			t.Fatalf("the old answer is not attached: %+v", again.Receipt)
		}
		other := f.act(c, b, "", "step-1", callOf("send", "mail", "something else"))
		wantState(t, other, StateConflict)
		if f.sent("mail/hello") != 1 || f.sent("mail/something else") != 0 {
			t.Fatalf("outside: %v", f.outside)
		}
	})
}

func TestAuthorMustHaveSeenTheLastChange(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		wantState(t, f.act(a, b, "chat-a", "", callOf("add", "file", "1")), StateOK)
		f.agree()
		wantState(t, f.act(c, b, "chat-c", "", callOf("add", "file", "2")), StateOK)
		f.agree()
		// Device a has the record already, but its conversation has not seen it.
		news := f.act(a, b, "chat-a", "", callOf("add", "file", "3"))
		wantState(t, news, StateNews)
		if len(news.Receipt.Now) != 1 || news.Receipt.Now[0].Rev != 2 {
			t.Fatalf("no news inside: %+v", news.Receipt)
		}
		wantState(t, f.act(a, b, "chat-a", "", callOf("add", "file", "3")), StateOK)
		if got := b.host.list("file"); !slices.Equal(got, []string{"1", "2", "3"}) {
			t.Fatalf("b has %v", got)
		}
	})
}

func TestStaleOrderFromASplitIsNotExecuted(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		wantState(t, f.act(a, b, "x", "", callOf("add", "file", "1")), StateOK)
		f.agree()
		f.net.set("a", "b", false)
		f.eventually("a alone", func() bool { return len(a.Online(f.contour)) == 1 })
		waiting := f.act(a, b, "x", "", callOf("add", "file", "from a"))
		wantState(t, waiting, StateOpen)
		wantState(t, f.act(c, b, "y", "", callOf("add", "file", "from c")), StateOK)
		f.net.set("a", "b", true)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		got, err := a.Answer(ctx, f.contour, waiting.ID, "x")
		if err != nil {
			t.Fatal(err)
		}
		wantState(t, got, StateNews)
		if list := b.host.list("file"); !slices.Equal(list, []string{"1", "from c"}) {
			t.Fatalf("b has %v", list)
		}
	})
}

func TestManualChangeIsNoticedBeforeActing(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		wantState(t, f.act(a, b, "x", "", callOf("add", "file", "1")), StateOK)
		b.host.mu.Lock()
		b.host.disk["file"] = []string{"1", "by hand"}
		b.host.mu.Unlock()
		wantState(t, f.act(a, b, "x", "", callOf("add", "file", "2")), StateNews)
		if len(b.host.ran) != 1 {
			t.Fatalf("acted over a change nobody had seen: %v", b.host.list("file"))
		}
		history, err := a.History(f.contour, b.ID(), "file")
		if err != nil || len(history) != 2 || history[0].State != "outside" {
			t.Fatalf("history %+v, %v", history, err)
		}
		wantState(t, f.act(a, b, "x", "", callOf("add", "file", "2")), StateOK)
	})
}

func TestReadShowsTheConversationTheLastChange(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		wantState(t, f.act(a, b, "x", "", callOf("add", "file", "1")), StateOK)
		f.agree()
		wantState(t, f.act(c, b, "y", "", callOf("add", "file", "2")), StateOK)
		f.agree()
		if _, err := a.Read(context.Background(), f.contour, Action{Node: b.ID(), Session: "x", Call: callOf("get", "file", "")}); err != nil {
			t.Fatal(err)
		}
		wantState(t, f.act(a, b, "x", "", callOf("add", "file", "3")), StateOK)
	})
}

func TestDangerousOrderNeedsAnotherDevice(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		b.host.disk["file"] = []string{"precious"}
		i := f.act(a, b, "", "", callOf("wipe", "file", ""))
		wantState(t, i, StateApproval)
		if err := a.Approve(f.contour, i.ID, i.Sum, true); err == nil {
			t.Fatal("the author confirmed its own order")
		}
		f.agree()
		if err := c.Approve(f.contour, i.ID, i.Sum, true); err != nil {
			t.Fatal(err)
		}
		f.eventually("done after the second signature", func() bool {
			o, _ := a.Overview(f.contour)
			return len(o.Open) == 0 && len(o.Recent) == 1 && o.Recent[0].State == StateOK
		})
		if len(b.host.list("file")) != 0 {
			t.Fatal("not wiped")
		}
		b.host.disk["file"] = []string{"precious"}
		i = f.act(a, b, "", "", callOf("wipe", "file", ""))
		if i.State == StateNews {
			i = f.act(a, b, "", "", callOf("wipe", "file", ""))
		}
		wantState(t, i, StateApproval)
		if err := b.Approve(f.contour, i.ID, i.Sum, false); err != nil {
			t.Fatal(err)
		}
		f.eventually("refused", func() bool {
			o, _ := a.Overview(f.contour)
			return slices.ContainsFunc(o.Recent, func(x IntentState) bool { return x.ID == i.ID && x.State == StateDenied })
		})
		if len(b.host.list("file")) != 1 {
			t.Fatal("wiped after a refusal")
		}
	})
}

// A modified device can write any record it likes; its own signature under its
// own order must still not count as the second one.
func TestForgedSecondSignatureOfTheAuthorIsNotEnough(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.host.disk["file"] = []string{"precious"}
		i := f.act(a, b, "", "", callOf("wipe", "file", ""))
		wantState(t, i, StateApproval)
		c, _ := a.Node.contour(f.contour)
		c.mu.Lock()
		err := c.commit(item{kindApproval, approval{i.ID, i.sum(), true}})
		c.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		f.agree()
		time.Sleep(time.Minute)
		if len(b.host.list("file")) != 1 {
			t.Fatal("one device alone did a dangerous action")
		}
	})
}

func TestApprovalCoversOnlyWhatWasShown(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.host.disk["file"] = []string{"1"}
		i := f.act(a, b, "", "", callOf("wipe", "file", ""))
		c, _ := b.Node.contour(f.contour)
		c.mu.Lock()
		err := c.commit(item{kindApproval, approval{i.ID, "another content", true}})
		c.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if len(b.host.list("file")) != 1 {
			t.Fatal("a signature for something else was accepted")
		}
	})
}

func TestCrashInTheMiddleGivesAnUnknownOutcome(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		crashed := make(chan bool, 1)
		b.host.override(func(call Call) *Outcome {
			if b.host.args(call).Item == "boom" {
				b.dead.Store(true) // the message left, then the power went off
				b.host.w.mu.Lock()
				b.host.w.outside["mail/boom"]++
				b.host.w.mu.Unlock()
				crashed <- true
			}
			return nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		i, err := a.Order(ctx, f.contour, Action{Node: b.ID(), Step: "s", Call: callOf("send", "mail", "boom")}, false)
		if err != nil {
			t.Fatal(err)
		}
		<-crashed
		b.crash()
		b.host.override(nil)
		sent := f.sent("mail/boom")
		b.start()
		f.eventually("the outcome is unknown", func() bool {
			o, _ := a.Overview(f.contour)
			return len(o.Open) == 1 && o.Open[0].State == StateUnknown
		})
		again := f.act(a, b, "", "s", callOf("send", "mail", "boom"))
		wantState(t, again, StateRepeat)
		if f.sent("mail/boom") != sent {
			t.Fatal("repeated blindly")
		}
		if err := a.Decide(f.contour, i.ID, false); err != nil {
			t.Fatal(err)
		}
		f.eventually("a person says it did not happen", func() bool {
			o, _ := b.Overview(f.contour)
			return len(o.Open) == 0
		})
		wantState(t, f.act(a, b, "", "s", callOf("send", "mail", "boom")), StateOK)
	})
}

func TestCrashOnOwnDiskIsAnsweredByTheDisk(t *testing.T) {
	for _, landed := range []bool{true, false} {
		t.Run(fmt.Sprint(landed), func(t *testing.T) {
			inBubble(t, func(t *testing.T, f *fixture) {
				a, b := f.device("a"), f.device("b")
				f.join(a, b)
				crashed := make(chan bool, 1)
				b.host.override(func(call Call) *Outcome {
					b.dead.Store(true)
					if landed {
						b.host.mu.Lock()
						b.host.disk["file"] = append(b.host.disk["file"], "1")
						b.host.mu.Unlock()
					}
					crashed <- true
					return &Outcome{Error: "power"}
				})
				i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("add", "file", "1")}, false)
				if err != nil {
					t.Fatal(err)
				}
				<-crashed
				b.crash()
				b.host.override(nil)
				b.start()
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
				defer cancel()
				i, err = a.Answer(ctx, f.contour, i.ID, "")
				if err != nil {
					t.Fatal(err)
				}
				wantState(t, i, map[bool]string{true: StateOK, false: StateAbsent}[landed])
			})
		})
	}
}

func TestRestoredDeviceWaitsForItsRecords(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		wantState(t, f.act(a, b, "", "one", callOf("send", "mail", "1")), StateOK)
		b.stop()
		old := b.snapshot()
		b.start()
		wantState(t, f.act(a, b, "", "two", callOf("send", "mail", "2")), StateOK)
		wantState(t, f.act(a, b, "", "", callOf("add", "file", "x")), StateOK)
		f.agree()
		b.stop()
		b.restore(old)
		b.host.disk = map[string][]string{} // the disk went back as well
		f.net.set("a", "b", false)
		b.start()
		if o, _ := b.Overview(f.contour); o.Behind == 0 {
			t.Fatal("the device does not notice that its records are missing")
		}
		again, err := c.Order(context.Background(), f.contour, Action{Node: b.ID(), Step: "two", Call: callOf("send", "mail", "2")}, false)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		if f.sent("mail/2") != 1 {
			t.Fatal("acted without its own records")
		}
		f.net.set("a", "b", true)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if again, err = c.Answer(ctx, f.contour, again.ID, ""); err != nil {
			t.Fatal(err)
		}
		wantState(t, again, StateRepeat)
		f.eventually("the lost file is reported", func() bool {
			o, _ := a.Overview(f.contour)
			return slices.ContainsFunc(o.Recent, func(i IntentState) bool { return i.State == StateReverted })
		})
		f.agree()
	})
}

// The disk goes back while something else is at work on the same resource. The
// comparison has to wait for it, not to be skipped.
func TestRollbackIsNoticedOnABusyResource(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		done := f.order(a, b, callOf("add", "file", "x"))
		wantState(t, done, StateOK)
		if !b.Node.acquire([]string{"file"}) {
			t.Fatal("the file is busy")
		}
		b.host.set("file")
		c, _ := b.Node.contour(f.contour)
		c.mu.Lock()
		c.restored = true
		c.poke()
		c.mu.Unlock()
		state := func() string {
			i, err := a.Answer(context.Background(), f.contour, done.ID, "")
			if err != nil {
				t.Fatal(err)
			}
			return i.State
		}
		time.Sleep(10 * time.Second)
		if got := state(); got != StateOK {
			t.Fatalf("looked at a busy file: %s", got)
		}
		b.Node.release([]string{"file"})
		f.eventually("the rollback is reported", func() bool { return state() == StateReverted })
		f.agree()
	})
}

// The records of this device come back before the order they answer. The change
// is not somebody else's: the comparison waits for the order.
func TestRollbackWaitsForTheOrderBehindIt(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		done := f.order(a, b, callOf("add", "file", "x"))
		wantState(t, done, StateOK)
		f.agree()
		b.host.set("file")
		c, _ := b.Node.contour(f.contour)
		state := func() string {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.v.intents[done.ID].state()
		}
		c.mu.Lock()
		c.v.intents[done.ID].known = false // as before the author's records arrive
		c.restored, c.returned = true, time.Now()
		c.poke()
		c.mu.Unlock()
		time.Sleep(5500 * time.Millisecond) // between two tries
		// An order that comes meanwhile waits as well: it would hide the rollback behind its own change.
		next, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("add", "file", "y")}, false)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Second)
		c.mu.Lock()
		_, waits := c.unchecked["file"]
		early := c.v.intents[next.ID].state()
		c.v.intents[done.ID].known = true
		c.mu.Unlock()
		if !waits || early != StateOpen {
			t.Fatalf("waits: %v; the order that came meanwhile is %s", waits, early)
		}
		f.eventually("the rollback is reported", func() bool { return state() == StateReverted })
		if i, err := a.Answer(context.Background(), f.contour, next.ID, ""); err != nil || i.State != StateNews {
			t.Fatalf("the author did not know about the rollback, but the order is %s (%v)", i.State, err)
		}
	})
}

// Somebody brings an old copy of the file back while the device works. The
// next order meets it and must not hide it behind its own change.
func TestRollbackIsNoticedByTheNextOrder(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		first := f.order(a, b, callOf("add", "file", "x"))
		second := f.order(a, b, callOf("add", "file", "y"))
		wantState(t, second, StateOK)
		b.host.set("file", "x")
		wantState(t, f.order(a, b, callOf("add", "file", "z")), StateNews)
		f.agree()
		for id, want := range map[string]string{first.ID: StateOK, second.ID: StateReverted} {
			i, err := a.Answer(context.Background(), f.contour, id, "")
			if err != nil || i.State != want {
				t.Errorf("%s is %s, want %s (%v)", id, i.State, want, err)
			}
		}
	})
}

// Somebody updates the file by hand. The device went on, not back: what was
// ordered before stays done.
func TestUpdateByHandUndoesNothing(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		first := f.order(a, b, callOf("add", "file", "x"))
		second := f.order(a, b, callOf("add", "file", "y"))
		wantState(t, second, StateOK)
		b.host.set("file", "a new version")
		b.stop()
		b.start()
		f.eventually("the change is noticed", func() bool {
			history, err := a.History(f.contour, b.ID(), "file")
			return err == nil && len(history) == 3
		})
		for _, id := range []string{first.ID, second.ID} {
			i, err := a.Answer(context.Background(), f.contour, id, "")
			if err != nil || i.State != StateOK {
				t.Errorf("%s is %s (%v)", id, i.State, err)
			}
		}
	})
}

func TestLostForGoodMeansAskBeforeRepeating(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.stop()
		old := b.snapshot()
		b.start()
		task, err := a.Give(f.contour, Task{Title: "write", On: a.ID()})
		if err != nil {
			t.Fatal(err)
		}
		f.agree()
		// The answer to this order exists only on b.
		f.net.set("a", "b", false)
		c, _ := b.Node.contour(f.contour)
		c.mu.Lock()
		err = c.commit(item{kindIntent, b.numbered(Intent{Effect: "step", Task: task.ID, Owner: b.ID(), By: b.ID(), Call: callOf("send", "mail", "1")})})
		c.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		f.eventually("sent once", func() bool { return f.sent("mail/1") == 1 })
		time.Sleep(5 * time.Second)
		b.stop()
		b.restore(old)
		b.start()
		if err := b.AcceptLoss(f.contour); err != nil {
			t.Fatal(err)
		}
		f.net.set("a", "b", true)
		f.agree()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		i, err := a.Order(ctx, f.contour, Action{Node: b.ID(), Task: task.ID, Step: "step", Call: callOf("send", "mail", "1")}, true)
		if err != nil {
			t.Fatal(err)
		}
		wantState(t, i, StateUnknown)
		if f.sent("mail/1") != 1 {
			t.Fatal("repeated an action nobody remembers")
		}
		fresh := f.act(a, b, "", "", callOf("send", "mail", "2"))
		wantState(t, fresh, StateOK)
	})
}

func TestExpiredAndRecalledOrdersDoNotRun(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.stop()
		short, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), TTL: time.Minute, Call: callOf("send", "mail", "short")}, false)
		if err != nil {
			t.Fatal(err)
		}
		back, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "back")}, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Recall(f.contour, back.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Minute)
		b.start()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		short, _ = a.Answer(ctx, f.contour, short.ID, "")
		wantState(t, short, StateExpired)
		time.Sleep(time.Minute)
		if f.sent("mail/short")+f.sent("mail/back") != 0 {
			t.Fatalf("outside: %v", f.outside)
		}
	})
}

func TestRightsAndTheLocalSwitch(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b)
		f.admit(a, c, []string{RightExecute, RightRead})
		if _, err := c.Order(context.Background(), f.contour, Action{Node: a.ID(), Call: callOf("add", "file", "x")}, false); err == nil {
			t.Fatal("a device without the right gave an order")
		}
		// A modified device writes the order anyway.
		cc, _ := c.Node.contour(f.contour)
		cc.mu.Lock()
		err := cc.commit(item{kindIntent, c.numbered(Intent{Effect: "forged", Owner: a.ID(), Call: callOf("add", "file", "x")})})
		cc.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		f.eventually("the forged order is denied", func() bool {
			o, _ := c.Overview(f.contour)
			return len(o.Recent) == 1 && o.Recent[0].State == StateDenied
		})
		if err := b.Accept(f.contour, false); err != nil {
			t.Fatal(err)
		}
		wantState(t, f.act(a, b, "", "", callOf("add", "file", "x")), StateDenied)
		if _, err := a.Read(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("get", "file", "")}); err == nil {
			t.Fatal("read from a device that is closed to the others")
		}
		if err := b.Accept(f.contour, true); err != nil {
			t.Fatal(err)
		}
		wantState(t, f.act(a, b, "", "", callOf("add", "file", "x")), StateOK)
	})
}

func TestExpelledDeviceIsCutOff(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		wantState(t, f.act(c, b, "", "", callOf("send", "mail", "before")), StateOK)
		f.agree()
		f.net.set("a", "c", false)
		// Written after the expulsion as far as the others can tell.
		if _, err := c.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "after")}, false); err != nil {
			t.Fatal(err)
		}
		if err := a.Expel(f.contour, c.ID()); err != nil {
			t.Fatal(err)
		}
		wantState(t, f.act(a, b, "", "", callOf("send", "mail", "secret")), StateOK)
		f.net.set("a", "c", true)
		f.eventually("the expelled device learns it", func() bool {
			o, _ := c.Overview(f.contour)
			return !o.Member
		})
		time.Sleep(time.Minute)
		if f.sent("mail/after") != 0 {
			t.Fatal("an order of an expelled device was carried out")
		}
		if strings.Contains(c.picture(f.contour), "secret") || c.keyCount(f.contour) != 3 {
			t.Fatal("an expelled device got the new key")
		}
		o, _ := a.Overview(f.contour)
		if len(o.Nodes) != 2 || o.Epoch != 4 {
			t.Fatalf("nodes %d, epoch %d", len(o.Nodes), o.Epoch)
		}
	})
}

// A member that has not heard of the expulsion yet passes late records on.
func TestLateRecordsOfAnExpelledDeviceAreRefused(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		if err := c.AddLink("b:1"); err != nil {
			t.Fatal(err)
		}
		f.eventually("c is connected to b as well", func() bool { return c.direct(b) })
		task, err := a.Give(f.contour, Task{Title: "x", On: a.ID()})
		if err != nil {
			t.Fatal(err)
		}
		f.agree()
		f.net.set("a", "b", false)
		f.net.set("a", "c", false)
		if err := a.Expel(f.contour, c.ID()); err != nil {
			t.Fatal(err)
		}
		late, err := c.Order(context.Background(), f.contour, Action{Node: a.ID(), Call: callOf("send", "mail", "late")}, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Cancel(f.contour, task.ID, "not needed"); err != nil {
			t.Fatal(err)
		}
		has := func(d *device) bool { return strings.Contains(d.picture(f.contour), late.ID) }
		f.eventually("b took it in good faith", func() bool { return has(b) })
		f.net.set("a", "b", true)
		f.within(5*time.Minute, "b knows about the expulsion", func() bool { o, _ := b.Overview(f.contour); return len(o.Nodes) == 2 })
		time.Sleep(2 * time.Minute)
		if has(a) || f.sent("mail/late") != 0 {
			t.Fatal("a record written after the expulsion was accepted")
		}
		if x, y := f.taskState(a, task.ID).State, f.taskState(b, task.ID).State; x != y || y == TaskCancelled {
			t.Fatalf("the task is %s on a and %s on b, who had heard of the cancellation", x, y)
		}
	})
}

func (d *device) keyCount(contour string) int {
	c, _ := d.Node.contour(contour)
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.keys)
}

func TestSealedCarrierCannotRead(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b)
		f.admit(b, a, AllRights)
		f.admit(b, c, []string{RightCompute})
		wantState(t, f.act(a, b, "", "", callOf("send", "mail", "private words")), StateOK)
		cc, _ := c.Node.contour(f.contour)
		f.eventually("the carrier has the records", func() bool {
			ac, _ := a.Node.contour(f.contour)
			ac.mu.Lock()
			own := ac.j.length(ac.own)
			ac.mu.Unlock()
			cc.mu.Lock()
			defer cc.mu.Unlock()
			return cc.j.length(ac.own) == own && own > 0
		})
		if c.keyCount(f.contour) != 0 || strings.Contains(c.picture(f.contour), "private") {
			t.Fatal("a carrier can read the contour")
		}
		// It still lends its model: the request is sealed for it alone.
		c.host.infer = func(_ context.Context, q json.RawMessage, _ func(string)) (json.RawMessage, error) { return q, nil }
		got, err := a.Infer(context.Background(), f.contour, c.ID(), json.RawMessage(`{"q":1}`), nil)
		if err != nil || string(got) != `{"q":1}` {
			t.Fatalf("%s, %v", got, err)
		}
		if _, err := c.Read(context.Background(), f.contour, Action{Node: a.ID(), Call: callOf("get", "file", "")}); err == nil {
			t.Fatal("a carrier read a device")
		}
	})
}

func TestModelAnswerIsNotComputedTwice(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.host.infer = func(_ context.Context, q json.RawMessage, emit func(string)) (json.RawMessage, error) {
			for k := range 180 {
				emit(fmt.Sprintf("%d ", k))
				time.Sleep(time.Second)
			}
			return json.RawMessage(`"answer"`), nil
		}
		var text strings.Builder
		type result struct {
			raw json.RawMessage
			err error
		}
		got := make(chan result, 1)
		go func() {
			raw, err := a.Infer(context.Background(), f.contour, b.ID(), json.RawMessage(`{"q":1}`), func(s string) { text.WriteString(s) })
			got <- result{raw, err}
		}()
		time.Sleep(20 * time.Second)
		f.net.set("a", "b", false)
		time.Sleep(12 * time.Second)
		f.net.set("a", "b", true)
		r := <-got
		if r.err != nil || string(r.raw) != `"answer"` || b.host.asked != 1 {
			t.Fatalf("%s, %v, asked %d times", r.raw, r.err, b.host.asked)
		}
		want := ""
		for k := range 180 {
			want += fmt.Sprintf("%d ", k)
		}
		if text.String() != want {
			t.Fatalf("the text on the way has holes or repeats: %q", text.String())
		}
	})
}

// Losing the asker is no reason to stop a model; its own word is.
func TestStopReachesTheModelOfAnotherDevice(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		var working atomic.Int64
		b.host.infer = func(ctx context.Context, _ json.RawMessage, emit func(string)) (json.RawMessage, error) {
			working.Add(1)
			defer working.Add(-1)
			emit("thinking")
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ctx, stop := context.WithCancel(context.Background())
		over := make(chan error, 1)
		go func() {
			_, err := a.Infer(ctx, f.contour, b.ID(), json.RawMessage(`{"q":1}`), func(string) {})
			over <- err
		}()
		f.eventually("the model works", func() bool { return working.Load() == 1 })
		f.net.set("a", "b", false)
		time.Sleep(10 * time.Second)
		f.net.set("a", "b", true)
		time.Sleep(20 * time.Second)
		if working.Load() != 1 {
			t.Fatal("a broken connection stopped the model")
		}
		stop()
		if err := <-over; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		f.within(time.Minute, "the model stops", func() bool { return working.Load() == 0 })
	})
}

func TestALongChatWithAModelOfAnotherDevice(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.host.infer = func(_ context.Context, q json.RawMessage, _ func(string)) (json.RawMessage, error) { return q, nil }
		for k := range 3 * maxAnswers {
			q := json.RawMessage(fmt.Sprintf(`{"q":%d}`, k))
			if got, err := a.Infer(context.Background(), f.contour, b.ID(), q, nil); err != nil || string(got) != string(q) {
				t.Fatalf("question %d: %s, %v", k, got, err)
			}
		}
	})
}

// A task makes its carrier act, so a device that takes no orders takes no tasks
// of the others either, and lets go of one when its owner changes his mind.
func TestTaskNeedsTheConsentOfItsDevice(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		var working atomic.Int64
		b.host.carry = func(ctx context.Context, _ *Run) { working.Add(1); <-ctx.Done(); working.Add(-1) }
		if err := b.Accept(f.contour, false); err != nil {
			t.Fatal(err)
		}
		task, err := a.Give(f.contour, Task{Title: "work there", On: b.ID()})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Minute)
		if d, _ := a.TaskOf(f.contour, task.ID); d.State != "waiting" || working.Load() != 0 {
			t.Fatalf("taken without consent: %+v", d)
		}
		if err := b.Accept(f.contour, true); err != nil {
			t.Fatal(err)
		}
		f.eventually("b works on it", func() bool { return working.Load() == 1 })
		if err := b.Accept(f.contour, false); err != nil {
			t.Fatal(err)
		}
		f.eventually("b lets go", func() bool { return working.Load() == 0 })
		if err := b.Accept(f.contour, true); err != nil {
			t.Fatal(err)
		}
		f.eventually("b goes on", func() bool { return working.Load() == 1 })
		if err := a.Permit(f.contour, b.ID(), []string{RightCommand, RightCompute, RightRead}); err != nil {
			t.Fatal(err)
		}
		f.eventually("without the right it lets go as well", func() bool { return working.Load() == 0 })
	})
}

func TestFaultLeavesThePictureWhenItIsOver(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		faults := func(d *device) (out []string) {
			f.agree()
			o, err := d.Overview(f.contour)
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range o.Faults {
				out = append(out, x.Source+" "+x.Text)
			}
			return out
		}
		b.Report("disk", "is slow")
		b.Report("disk", "is full")
		b.Report("net", "is down")
		if got := faults(a); len(got) != 2 || !slices.Contains(got, "disk is full") {
			t.Fatalf("the last word of every source: %v", got)
		}
		c, _ := b.Node.contour(f.contour)
		length := func() uint64 { c.mu.Lock(); defer c.mu.Unlock(); return c.j.length(c.own) }
		at := length()
		b.Report("disk", "is full")
		b.Report("fan", "")
		if length() != at {
			t.Fatal("the same word is written again")
		}
		b.Report("disk", "")
		if got := faults(a); !slices.Equal(got, []string{"net is down"}) {
			t.Fatalf("an old fault stays: %v", got)
		}
	})
}

func TestTwoSignedHistoriesAreReported(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.Report("disk", "is slow")
		f.agree()
		c, _ := b.Node.contour(f.contour)
		c.mu.Lock()
		feed := c.own
		h := header{V: 1, Contour: c.id, Author: b.ID(), Launch: feed.Launch, Seq: c.j.length(feed) + 1, Prev: sumOf([]byte("another past")), Epoch: c.m.Epoch}
		r, err := newRecord(b.o.Signer, h, c.keys[c.m.Epoch], kindFault, Fault{ID: "x"})
		c.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		ac, _ := a.Node.contour(f.contour)
		if _, err := ac.receive(feed, []record{r}); !errors.Is(err, errForked) {
			t.Fatalf("a forked feed was accepted: %v", err)
		}
	})
}

// An order that waits for a confirmation can be withdrawn like any other, and
// a confirmation that comes after that changes nothing.
func TestOrderInApprovalCanBeWithdrawn(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		b.host.disk["file"] = []string{"precious"}
		i := f.act(a, b, "", "", callOf("wipe", "file", ""))
		wantState(t, i, StateApproval)
		f.agree()
		if err := a.Recall(f.contour, i.ID); err != nil {
			t.Fatal(err)
		}
		f.eventually("it is withdrawn everywhere", func() bool {
			for _, d := range f.devices {
				if d.stateOf(f.contour, i.ID) != StateRecalled {
					return false
				}
			}
			return true
		})
		if err := c.Approve(f.contour, i.ID, i.Sum, true); err == nil {
			t.Fatal("a withdrawn order was confirmed")
		}
		// Confirmed on a device that had not heard of it.
		c.forge(f.contour, 1, kindApproval, approval{i.ID, i.sum(), true})
		var looks atomic.Int64
		b.host.watch(func(Call) { looks.Add(1) })
		time.Sleep(time.Minute)
		if looks.Load() > 0 || len(b.host.list("file")) != 1 || b.stateOf(f.contour, i.ID) != StateRecalled {
			t.Fatalf("%d attempts, %v left, %s", looks.Load(), b.host.list("file"), b.stateOf(f.contour, i.ID))
		}
	})
}

// A start that cannot be written down is tried again, but not without a pause.
func TestStartThatCannotBeWrittenWaits(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		var full atomic.Bool
		var looks atomic.Int64
		a, b := f.device("a"), f.device("b", fullDisk(&full))
		f.join(a, b)
		b.host.watch(func(Call) { full.Store(true); looks.Add(1) })
		i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "1")}, false)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		if n := looks.Load(); n < 5 || n > 40 {
			t.Fatalf("%d attempts in half a minute", n)
		}
		b.host.watch(nil)
		full.Store(false)
		f.eventually("the order is done", func() bool { return a.stateOf(f.contour, i.ID) == StateOK })
	})
}

// A device that may not read any more cannot answer, so it does not start.
func TestDeviceThatCannotAnswerDoesNotAct(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		f.agree()
		b.stop()
		i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "1")}, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.Permit(f.contour, b.ID(), []string{RightCommand, RightExecute}); err != nil {
			t.Fatal(err)
		}
		var looks atomic.Int64
		b.host.watch(func(Call) { looks.Add(1) })
		b.start()
		time.Sleep(time.Minute)
		if f.sent("mail/1") != 0 || looks.Load() > 0 {
			t.Fatalf("sent %d, %d attempts", f.sent("mail/1"), looks.Load())
		}
		if err := a.Permit(f.contour, b.ID(), AllRights); err != nil {
			t.Fatal(err)
		}
		f.eventually("the order is done", func() bool { return a.stateOf(f.contour, i.ID) == StateOK })
	})
}

// Whatever a tool answers, the device goes on: an answer that fits into no
// record is cut.
func TestAnyAnswerFitsIntoTheJournal(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b)
		f.admit(a, c, []string{RightRead})
		quoted := func(s string) json.RawMessage { raw, _ := json.Marshal(s); return raw }
		pages, _ := encode(strings.Repeat("<p>&", 30_000)) // six times longer with the escapes for web pages
		results := map[string]json.RawMessage{
			"letters": quoted("tx" + strings.Repeat("é", 100_000)),
			"page":    pages,
			"broken":  json.RawMessage(`{"cut": "in the mid`),
		}
		b.host.override(func(call Call) *Outcome {
			if raw, ok := results[b.host.args(call).Item]; ok {
				return &Outcome{Result: raw}
			}
			if b.host.args(call).Item == "error" {
				return &Outcome{Error: strings.Repeat("défaut ", 100_000)}
			}
			return nil
		})
		// An order of somebody who may give none, with a name longer than a record.
		c.forge(f.contour, 1, kindIntent, c.numbered(Intent{Effect: "x", Owner: b.ID(), Call: Call{Tool: strings.Repeat(`"`, 100_000)}, At: 1}))
		for item, want := range map[string]string{"letters": StateOK, "page": StateOK, "broken": StateOK, "error": StateFailed, "small": StateOK} {
			i := f.act(a, b, "", "", callOf("send", "mail", item))
			if i.State != want {
				t.Errorf("%s: %s, want %s", item, i.State, want)
			}
			if r := i.Receipt; r != nil && len(r.Result) > 0 && !json.Valid(r.Result) {
				t.Errorf("%s: the result is not JSON", item)
			}
			if item == "page" && string(i.Receipt.Result) != string(pages) {
				t.Errorf("a page of %d bytes was cut to %d", len(pages), len(i.Receipt.Result))
			}
		}
		if _, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Step: strings.Repeat("s", 1000), Call: callOf("send", "mail", "1")}, false); err == nil {
			t.Error("a step with an endless name was ordered")
		}
		if _, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("add", strings.Repeat("r", 1000), "1")}, false); err == nil {
			t.Error("a resource with an endless name was ordered")
		}
	})
}

// What a device ordered while it held a task does not start after another one
// took the task over; a step under another name would be done twice.
func TestOrderOfTheFormerHolderDoesNotStart(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		b.host.think, c.host.think = false, false
		cut := make(chan bool)
		send := func(d *device, step string) func(context.Context, *Run) {
			return func(ctx context.Context, r *Run) {
				if d == a {
					<-cut
				}
				if i, _ := r.Order(ctx, Action{Node: b.ID(), Step: step, Call: callOf("send", "mail", "report")}); i.State == StateOK {
					_ = r.Finish(TaskDone, "sent")
				}
				<-ctx.Done()
			}
		}
		a.host.carry, c.host.carry = send(a, "send-report"), send(c, "mail-the-report")
		task, err := a.Give(f.contour, Task{Title: "send the report"})
		if err != nil {
			t.Fatal(err)
		}
		f.eventually("a holds it", func() bool { return f.taskState(c, task.ID).Holder == a.ID() })
		f.net.set("a", "b", false)
		cut <- true
		c.host.mu.Lock()
		c.host.think = true
		c.host.mu.Unlock()
		f.eventually("c did the work", func() bool { return f.taskState(c, task.ID).State == TaskDone })
		f.net.set("a", "b", true)
		f.eventually("the order of a is refused", func() bool {
			for _, i := range f.taskState(a, task.ID).Orders {
				if i.By == a.ID() {
					return i.State == StateDenied
				}
			}
			return false
		})
		if f.sent("mail/report") != 1 {
			t.Fatalf("sent %d times", f.sent("mail/report"))
		}
	})
}

// An answer can overtake its order. Whoever takes the task over would see that
// something was done and not what, and do it again under another name.
func TestStepKnownOnlyByItsAnswer(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		for _, d := range f.devices {
			d.host.think = false
		}
		task, err := a.Give(f.contour, Task{Title: "report"})
		if err != nil {
			t.Fatal(err)
		}
		f.agree()
		f.net.set("a", "b", false)
		ac, _ := a.Node.contour(f.contour)
		bc, _ := b.Node.contour(f.contour)
		cc, _ := c.Node.contour(f.contour)
		first, err := ac.order(Action{Node: c.ID(), Task: task.ID, Epoch: 1, Step: "send-report", Call: callOf("order", "shop", "report")})
		if err != nil {
			t.Fatal(err)
		}
		f.eventually("c has done it", func() bool { return a.stateOf(f.contour, first.ID) == StateOK })
		bring := func(from *contour) {
			from.mu.Lock()
			records, err := from.j.read(from.own, 1, from.j.length(from.own), 1<<20)
			from.mu.Unlock()
			if err == nil {
				_, err = bc.receive(from.own, records)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		again := func() IntentState {
			i, err := bc.order(Action{Node: c.ID(), Task: task.ID, Epoch: 2, Step: "mail-the-report", Call: callOf("order", "shop", "report")})
			if err != nil {
				t.Fatal(err)
			}
			return i
		}
		bring(cc) // the answer without the order
		wantState(t, again(), StateNews)
		time.Sleep(2*patience - time.Second)
		wantState(t, again(), StateNews)
		bring(ac)
		if orders := f.taskState(b, task.ID).Orders; len(orders) != 1 || orders[0].State != StateOK || orders[0].Effect != "send-report" {
			t.Fatalf("the story is not complete: %+v", orders)
		}
		wantState(t, again(), StateOpen) // it knows what was done and still wants it
	})
}

// The order never comes when its author was removed before others had it.
func TestStepWhoseOrderNeverComes(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		a.host.think, b.host.think = false, false
		task, err := a.Give(f.contour, Task{Title: "report"})
		if err != nil {
			t.Fatal(err)
		}
		f.agree()
		b.forge(f.contour, 1, kindReceipt, Receipt{Intent: ownedID("i", a.ID(), "gone"), Effect: "send-report", Task: task.ID, State: StateOK, N: 1, At: time.Now().UnixMilli()})
		f.agree()
		ac, _ := a.Node.contour(f.contour)
		order := func() IntentState {
			i, err := ac.order(Action{Node: b.ID(), Task: task.ID, Epoch: 1, Step: "next", Call: callOf("send", "mail", "1")})
			if err != nil {
				t.Fatal(err)
			}
			return i
		}
		wantState(t, order(), StateNews)
		time.Sleep(2*patience + time.Second)
		wantState(t, order(), StateOpen)
	})
}

// A holder that was cut off and gave up does not close what another one works on.
func TestFailureOfTheFormerHolderDoesNotCount(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		b.host.think, c.host.think = false, false
		cut := make(chan bool)
		a.host.carry = func(ctx context.Context, r *Run) {
			<-cut
			time.Sleep(5 * time.Second)
			_ = r.Finish(TaskFailed, "my model is not reachable")
		}
		ready := make(chan bool)
		c.host.carry = func(ctx context.Context, r *Run) {
			select {
			case <-ready:
				_ = r.Finish(TaskDone, "all done")
			case <-ctx.Done():
			}
		}
		task, err := a.Give(f.contour, Task{Title: "long work"})
		if err != nil {
			t.Fatal(err)
		}
		f.eventually("a holds it", func() bool { return f.taskState(c, task.ID).Holder == a.ID() })
		f.net.set("a", "b", false)
		cut <- true
		c.host.mu.Lock()
		c.host.think = true
		c.host.mu.Unlock()
		f.eventually("c works on it", func() bool { return f.taskState(c, task.ID).Holder == c.ID() })
		f.net.set("a", "b", true)
		time.Sleep(time.Minute)
		if d := f.taskState(c, task.ID); d.State != "running" || d.Holder != c.ID() {
			t.Fatalf("the task is %s", d.State)
		}
		ready <- true
		f.eventually("all see it done", func() bool {
			return f.taskState(a, task.ID).State == TaskDone && f.taskState(b, task.ID).State == TaskDone
		})
	})
}

func TestOrderOfACancelledTaskDoesNotStart(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.stop()
		a.host.carry = func(ctx context.Context, r *Run) {
			ask, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, _ = r.Order(ask, Action{Node: b.ID(), Step: r.Task.Title, Call: callOf("send", "mail", r.Task.Title)})
			if r.Task.Title == "finished" {
				_ = r.Finish(TaskDone, "the rest is on its way")
			}
			<-ctx.Done()
		}
		tasks := map[string]Task{}
		for _, title := range []string{"cancelled", "finished"} {
			task, err := a.Give(f.contour, Task{Title: title, On: a.ID()})
			if err != nil {
				t.Fatal(err)
			}
			tasks[title] = task
		}
		time.Sleep(time.Minute)
		if err := a.Cancel(f.contour, tasks["cancelled"].ID, "not needed"); err != nil {
			t.Fatal(err)
		}
		b.start()
		f.eventually("both orders are answered", func() bool {
			return f.taskState(a, tasks["cancelled"].ID).Orders[0].State != StateOpen && f.taskState(a, tasks["finished"].ID).Orders[0].State != StateOpen
		})
		wantState(t, f.taskState(a, tasks["cancelled"].ID).Orders[0], StateDenied)
		wantState(t, f.taskState(a, tasks["finished"].ID).Orders[0], StateOK)
		if f.sent("mail/cancelled") != 0 || f.sent("mail/finished") != 1 {
			t.Fatalf("outside: %v", f.outside)
		}
	})
}

// What a conversation has seen outlives a restart, and one conversation too
// many does not make all others forget.
func TestConversationRemembersWhatItSaw(t *testing.T) {
	for name, between := range map[string]func(a *device){
		"restart": func(a *device) { a.stop(); a.start() },
		"power cut a moment later": func(a *device) {
			time.Sleep(2 * sightingsEvery)
			a.crash()
			a.start()
		},
		"many conversations": func(a *device) {
			c, _ := a.Node.contour(a.f.contour)
			c.mu.Lock()
			defer c.mu.Unlock()
			for k := range maxSessions - 1 {
				c.sight(fmt.Sprint("other", k))
			}
		},
	} {
		t.Run(strings.ReplaceAll(name, " ", "-"), func(t *testing.T) {
			inBubble(t, func(t *testing.T, f *fixture) {
				a, b, c := f.device("a"), f.device("b"), f.device("c")
				f.join(b, a, c)
				wantState(t, f.act(a, b, "chat-a", "", callOf("add", "file", "1")), StateOK)
				f.agree()
				wantState(t, f.act(c, b, "chat-c", "", callOf("add", "file", "2")), StateOK)
				f.agree()
				between(a)
				f.eventually("a is there", func() bool { return a.direct(b) })
				wantState(t, f.act(a, b, "chat-a", "", callOf("add", "file", "3")), StateNews)
				wantState(t, f.act(a, b, "chat-a", "", callOf("add", "file", "3")), StateOK)
			})
		})
	}
}

// "The target changed" alone does not let a conversation act: first the
// record of that change has to be here, or the conversation looks for itself.
func TestOrderWaitsForTheStoryBehindAChange(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		wantState(t, f.act(a, b, "chat", "", callOf("add", "file", "1")), StateOK)
		f.agree()
		wantState(t, f.act(c, b, "", "", callOf("add", "file", "2")), StateOK)
		f.agree()
		ac, _ := a.Node.contour(f.contour)
		bc, _ := b.Node.contour(f.contour)
		bc.mu.Lock()
		head := bc.v.head(b.ID(), "file")
		bc.mu.Unlock()
		order := func() IntentState {
			i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Session: "chat", Call: callOf("add", "file", "3")}, false)
			if err != nil {
				t.Fatal(err)
			}
			return i
		}
		// The records of b that explain the change are still on their way.
		ac.mu.Lock()
		key := chainKey(b.ID(), "file")
		whole := ac.v.chains[key]
		first := whole.log[0].Link
		ac.v.chains[key] = &chain{owner: b.ID(), head: first, ahead: map[[2]uint64]change{}}
		ac.digest("chat", IntentState{Intent: Intent{Owner: b.ID()}, State: StateNews, Receipt: &Receipt{State: StateNews, Now: []Base{head.base()}}})
		ac.mu.Unlock()
		for range 2 {
			if i := order(); i.State != StateNews {
				t.Fatalf("an order was built on hearsay: %s on %+v", i.State, i.Base)
			}
		}
		ac.mu.Lock()
		ac.v.chains[key] = whole
		ac.mu.Unlock()
		if i := order(); i.State != StateOpen {
			t.Fatalf("the records are here and the order is %s", i.State)
		}
	})
}

// "It did not happen" is an answer to one question. A device that lost its
// records after that asks again: the step may have been done meanwhile.
func TestVerdictIsAboutOneDoubt(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		task, err := a.Give(f.contour, Task{Title: "write", On: a.ID()})
		if err != nil {
			t.Fatal(err)
		}
		f.agree()
		order := func(by *device) (IntentState, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			return by.Order(ctx, f.contour, Action{Node: b.ID(), Task: task.ID, Step: "step", Call: callOf("send", "mail", "1")}, true)
		}
		b.stop()
		old := b.snapshot()
		b.start()
		f.net.set("a", "b", false)
		b.Node.Report("note", "something only b knows")
		restore := func(old string) {
			b.stop()
			b.restore(old)
			b.start()
			if err := b.AcceptLoss(f.contour); err != nil {
				t.Fatal(err)
			}
			f.net.set("a", "b", true)
		}
		restore(old)
		f.agree()
		first, err := order(a)
		if err != nil {
			t.Fatal(err)
		}
		wantState(t, first, StateUnknown)
		b.stop()
		old = b.snapshot()
		b.start()
		f.eventually("b is back", func() bool { return a.sees(f.contour, b.ID()) })
		b.host.watch(func(Call) { f.net.set("a", "b", false) }) // what b does from now on stays with it
		if err := a.Decide(f.contour, first.ID, false); err != nil {
			t.Fatal(err)
		}
		f.eventually("settled on b", func() bool { return b.stateOf(f.contour, first.ID) == StateAbsent })
		if i, err := order(b); err != nil || i.State != StateOK {
			t.Fatalf("%s %v", i.State, err)
		}
		b.host.watch(nil)
		restore(old)
		time.Sleep(2 * time.Minute)
		if state := a.stateOf(f.contour, first.ID); state != StateUnknown {
			t.Errorf("the old answer settled the new doubt: %s", state)
		}
		if i, err := order(a); err != nil || i.State == StateOK {
			t.Errorf("%s %v", i.State, err)
		}
		if f.sent("mail/1") != 1 {
			t.Fatalf("sent %d times", f.sent("mail/1"))
		}
		// What somebody saw stays true.
		if err := a.Decide(f.contour, first.ID, true); err != nil {
			t.Fatal(err)
		}
		f.eventually("settled", func() bool { return a.stateOf(f.contour, first.ID) == StateOK })
	})
}

// Two changes that wait for the disk do not take the same place in the chain.
func TestAnswersThatWaitForTheDiskFollowEachOther(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		wantState(t, f.act(a, b, "", "", callOf("add", "file", "1")), StateOK)
		f.agree()
		b.host.override(func(Call) *Outcome { // the action works, but the disk is full after it
			b.full.Store(true)
			b.host.set("file", "1", "2", "3")
			c, _ := b.Node.contour(f.contour)
			c.mu.Lock() // and somebody changed the file meanwhile
			c.owe(item{kindObserved, observed{c.links([]string{"file"}, nil, map[string]string{"file": digestOf([]string{"1", "x"})}, "", "outside"), "outside"}})
			c.mu.Unlock()
			return &Outcome{Result: json.RawMessage(`"done"`)}
		})
		i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("add", "file", "2")}, false)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Second)
		b.host.override(nil)
		b.full.Store(false)
		f.eventually("answered", func() bool { return a.stateOf(f.contour, i.ID) == StateOK })
		f.agree()
		c, _ := a.Node.contour(f.contour)
		c.mu.Lock()
		chain := c.v.chains[chainKey(b.ID(), "file")]
		rev, ahead := chain.head.Rev, len(chain.ahead)
		c.mu.Unlock()
		if rev != 3 || ahead != 0 {
			t.Fatalf("the chain is at %d with %d links beside it", rev, ahead)
		}
		wantState(t, f.act(a, b, "", "", callOf("add", "file", "4")), StateOK)
	})
}

// Somebody looked and said that a step did not happen. If the device did it
// after that and lost its records again, the old look says nothing.
func TestLookBeforeAnotherLossDoesNotCount(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		task, err := a.Give(f.contour, Task{Title: "write", On: a.ID()})
		if err != nil {
			t.Fatal(err)
		}
		f.agree()
		step := func(by *device) IntentState {
			t.Helper()
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			i, err := by.Order(ctx, f.contour, Action{Node: b.ID(), Task: task.ID, Step: "step", Call: callOf("send", "mail", "1")}, true)
			if err != nil {
				t.Fatal(err)
			}
			return i
		}
		forget := func(old string) { // what b did since the copy is known to nobody
			b.stop()
			b.restore(old)
			b.start()
			if err := b.AcceptLoss(f.contour); err != nil {
				t.Fatal(err)
			}
			f.net.set("a", "b", true)
			f.agree()
		}
		b.stop()
		old := b.snapshot()
		b.start()
		f.net.set("a", "b", false)
		if err := b.Accept(f.contour, true); err != nil {
			t.Fatal(err)
		}
		b.Node.Report("note", "something only b knows")
		forget(old)
		first := step(a)
		wantState(t, first, StateUnknown)
		if err := a.Decide(f.contour, first.ID, false); err != nil {
			t.Fatal(err)
		}
		f.eventually("settled", func() bool { return b.stateOf(f.contour, first.ID) == StateAbsent })
		b.stop()
		old = b.snapshot()
		b.start()
		f.net.set("a", "b", false)
		wantState(t, step(b), StateOK)
		forget(old)
		wantState(t, step(a), StateUnknown)
		if f.sent("mail/1") != 1 {
			t.Fatalf("sent %d times", f.sent("mail/1"))
		}
	})
}
