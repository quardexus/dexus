// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func (d *device) direct(to *device) bool {
	return slices.ContainsFunc(d.Links(), func(l LinkState) bool { return l.Node == to.ID() && l.Up })
}

func TestManualContourAddsNoConnections(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		o, _ := a.Overview(f.contour)
		if o.Links != LinksManual {
			t.Fatalf("a new contour is %q", o.Links)
		}
		f.eventually("a sees c through b", func() bool { return len(a.Online(f.contour)) == 3 })
		wantState(t, f.act(a, c, "", "", callOf("add", "file", "through b")), StateOK)
		if raw, err := a.Read(context.Background(), f.contour, Action{Node: c.ID(), Call: callOf("get", "file", "")}); err != nil || string(raw) != `["through b"]` {
			t.Fatalf("%s, %v", raw, err)
		}
		f.net.set("a", "b", false)
		time.Sleep(10 * time.Minute)
		if a.direct(c) || c.direct(a) || len(a.Online(f.contour)) != 1 {
			t.Fatalf("a manual contour connected by itself: %+v", a.Links())
		}
		f.net.set("a", "b", true)
		f.within(5*time.Minute, "only the lost connection comes back", func() bool { return a.direct(b) && len(a.Online(f.contour)) == 3 })
		if a.direct(c) {
			t.Fatal("connected to c")
		}
	})
}

// A host looks who is there only when it is told that something changed.
func TestHostHearsThatADeviceFellSilent(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		var known, told atomic.Int64
		look := func() { known.Store(int64(len(a.Online(f.contour)))); told.Add(1) }
		a.host.changed.Store(&look)
		look()
		f.within(time.Minute, "the host knows both", func() bool { return known.Load() == 2 })
		f.net.set("a", "b", false)
		f.within(2*time.Minute, "the host knows that b is gone", func() bool { return known.Load() == 1 })
		time.Sleep(10 * time.Minute)
		quiet := told.Load()
		time.Sleep(10 * time.Minute)
		if n := told.Load() - quiet; n > 0 {
			t.Fatalf("the same silence was announced %d times more", n)
		}
		f.net.set("a", "b", true)
		f.within(5*time.Minute, "the host knows that b is back", func() bool { return known.Load() == 2 })
	})
}

func TestStickyContourConnectsEveryoneAndHeals(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		if err := b.Configure(f.contour, "", LinksSticky); err != nil {
			t.Fatal(err)
		}
		f.eventually("a and c found each other", func() bool { return a.direct(c) && c.direct(a) })
		// b is gone for good; the other two do not need it.
		b.stop()
		b.dead.Store(true)
		wantState(t, f.act(a, c, "", "", callOf("add", "file", "x")), StateOK)
		f.net.set("a", "c", false)
		f.eventually("the path is cut", func() bool { return !a.direct(c) })
		f.net.set("a", "c", true)
		f.within(3*time.Minute, "it comes back by itself", func() bool { return a.direct(c) })
		f.devices = []*device{a, c}
	})
}

func TestTwoDevicesKeepOneLink(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		// Both sides also dial each other by hand, one of them by two names.
		f.net.mu.Lock()
		f.net.ports["a-too"] = f.net.ports["a"]
		f.net.mu.Unlock()
		if err := errors.Join(a.AddLink("b:1"), b.AddLink("a-too:1")); err != nil {
			t.Fatal(err)
		}
		f.net.set("a", "b", false)
		time.Sleep(time.Minute)
		f.net.set("a", "b", true)
		f.eventually("connected", func() bool { return a.direct(b) && b.direct(a) })
		time.Sleep(time.Minute)
		f.net.mu.Lock()
		before := f.net.dialed
		f.net.mu.Unlock()
		time.Sleep(10 * time.Minute)
		f.net.mu.Lock()
		defer f.net.mu.Unlock()
		if f.net.dialed != before || len(f.net.conns) > 1 {
			t.Fatalf("%d more calls, %d connections: the links fight", f.net.dialed-before, len(f.net.conns))
		}
	})
}

func TestInvitationIsForOneDeviceAndOneTime(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a)
		text, _, err := a.Invite(f.contour, []string{"a:1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Join(text, "b", "", true); err != nil {
			t.Fatal(err)
		}
		f.eventually("b waits", func() bool { return len(a.JoinRequests()) == 1 })
		if o, _ := a.Overview(f.contour); len(o.Nodes) != 1 {
			t.Fatal("inside before a person agreed")
		}
		r := a.JoinRequests()[0]
		if s := b.joinState(f.contour); s.Code == "" || s.Code != r.Code {
			t.Fatalf("codes %q and %q", s.Code, r.Code)
		}
		if err := a.Admit(r.ID, AllRights, false); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Join(text, "c", "", true); err != nil {
			t.Fatal(err)
		}
		f.eventually("the used invitation is refused", func() bool { return c.joinState(f.contour).State == "refused" })
		text, _, err = a.Invite(f.contour, []string{"a:1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Join(text, "c", "", true); err != nil {
			t.Fatal(err)
		}
		f.eventually("c waits", func() bool { return len(a.JoinRequests()) == 1 })
		if err := a.Refuse(a.JoinRequests()[0].ID); err != nil {
			t.Fatal(err)
		}
		f.eventually("a person refused", func() bool { return c.joinState(f.contour).State == "refused" })
		late, _, err := a.Invite(f.contour, []string{"a:1"})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(inviteTTL + time.Minute)
		if _, err := c.Join(late, "c", "", true); err != nil {
			t.Fatal(err)
		}
		f.eventually("the keeper refuses an old invitation", func() bool { return c.joinState(f.contour).State == "refused" })
		if _, err := c.Join("plexus1:nonsense", "c", "", true); err == nil {
			t.Fatal("nonsense is an invitation")
		}
		if _, _, err := b.Invite(f.contour, []string{"b:1"}); err == nil || !strings.Contains(err.Error(), "a") {
			t.Fatalf("somebody else than the keeper invites: %v", err)
		}
	})
}

func TestStrangerLearnsNothing(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, x := f.device("a"), f.device("b"), f.device("x")
		f.join(a, b)
		if err := x.AddLink("a:1"); err != nil {
			t.Fatal(err)
		}
		f.eventually("connected", func() bool { return x.direct(a) })
		x.mu.Lock()
		l := x.links[a.ID()]
		x.mu.Unlock()
		l.send(message{T: "want", Contour: f.contour, Heads: map[string]uint64{}})
		l.send(message{T: "ask", Contour: f.contour})
		f.eventually("the stranger is sent away", func() bool { return !l.alive() })
		if len(l.has) != 0 || len(x.Contours()) != 0 {
			t.Fatal("a stranger learned about a contour")
		}
		f.devices = []*device{a, b}
		x.stop()
	})
}

func TestHistoryOnlyWhenItIsGiven(t *testing.T) {
	for _, history := range []bool{true, false} {
		inBubble(t, func(t *testing.T, f *fixture) {
			a, b := f.device("a"), f.device("b")
			f.join(a)
			if _, err := a.Give(f.contour, Task{Title: "an old secret", On: a.ID()}); err != nil {
				t.Fatal(err)
			}
			text, _, err := a.Invite(f.contour, []string{"a:1"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.Join(text, "b", "", true); err != nil {
				t.Fatal(err)
			}
			f.eventually("b waits", func() bool { return len(a.JoinRequests()) == 1 })
			if err := a.Admit(a.JoinRequests()[0].ID, AllRights, history); err != nil {
				t.Fatal(err)
			}
			wantAfter := func(want int) func() bool {
				return func() bool { o, _ := b.Overview(f.contour); return len(o.Nodes) == 2 && len(o.Tasks) == want }
			}
			if history {
				f.eventually("the history is readable", wantAfter(1))
				return
			}
			f.eventually("b is inside", wantAfter(0))
			time.Sleep(time.Minute)
			if !wantAfter(0)() {
				t.Fatal("the history was given without a word")
			}
			if _, err := a.Give(f.contour, Task{Title: "new", On: a.ID()}); err != nil {
				t.Fatal(err)
			}
			f.eventually("new records are readable", wantAfter(1))
		})
	}
}

type memFile struct{ data []byte }

func (m *memFile) WriteAt(p []byte, off int64) (int, error) {
	if need := int(off) + len(p); need > len(m.data) {
		m.data = append(m.data, make([]byte, need-len(m.data))...)
	}
	return copy(m.data[off:], p), nil
}

func TestContentIsCopiedAndResumed(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		f.eventually("a sees c", func() bool { return len(a.Online(f.contour)) == 3 })
		want := bytes.Repeat([]byte("0123456789abcdef"), 200_000) // 3.2 MB through b
		c.host.blobs["app"], c.host.blobs["empty"] = want, nil
		got := &memFile{}
		size, err := a.Fetch(context.Background(), f.contour, c.ID(), "app", got, 0, 1<<30)
		if err != nil || size != int64(len(want)) || !bytes.Equal(got.data, want) {
			t.Fatalf("%d bytes, %v", size, err)
		}
		half := &memFile{data: slices.Clone(want[:1<<20])}
		if _, err := a.Fetch(context.Background(), f.contour, c.ID(), "app", half, 1<<20, 1<<30); err != nil || !bytes.Equal(half.data, want) {
			t.Fatalf("resumed copy: %v", err)
		}
		if size, err := a.Fetch(context.Background(), f.contour, c.ID(), "empty", &memFile{}, 0, 1<<30); size != 0 || err != nil && err != io.EOF {
			t.Fatalf("empty content: %d, %v", size, err)
		}
		if _, err := a.Fetch(context.Background(), f.contour, c.ID(), "missing", &memFile{}, 0, 1<<30); err == nil {
			t.Fatal("missing content arrived")
		}
	})
}

func TestTaskMovesToAnotherDevice(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		if err := b.Configure(f.contour, "", LinksSticky); err != nil {
			t.Fatal(err)
		}
		work := func(d *device) func(context.Context, *Run) {
			return func(ctx context.Context, r *Run) {
				for n := len(r.Steps()); n < 10; n++ {
					select {
					case <-time.After(5 * time.Second):
					case <-ctx.Done():
						return
					}
					if r.Save(d.name, nil) != nil {
						return
					}
				}
				_ = r.Finish(TaskDone, "by "+d.name)
			}
		}
		for _, d := range f.devices {
			d.host.carry = work(d)
		}
		f.agree()
		task, err := a.Give(f.contour, Task{Title: "ten steps"})
		if err != nil {
			t.Fatal(err)
		}
		holder := func() *device {
			d, _ := c.TaskOf(f.contour, task.ID)
			for _, x := range f.devices {
				if x.ID() == d.Holder {
					return x
				}
			}
			return nil
		}
		f.eventually("three steps are saved", func() bool { d, _ := c.TaskOf(f.contour, task.ID); return len(d.Progress) >= 3 })
		first := holder()
		first.crash()
		rest := slices.DeleteFunc(slices.Clone(f.devices), func(d *device) bool { return d == first })
		f.within(5*time.Minute, "another device finished it", func() bool {
			d, _ := rest[0].TaskOf(f.contour, task.ID)
			return d.State == TaskDone
		})
		d, _ := rest[0].TaskOf(f.contour, task.ID)
		if len(d.Progress) != 10 || d.Epoch < 2 || d.Holder == first.ID() {
			t.Fatalf("%d steps, epoch %d, %s", len(d.Progress), d.Epoch, d.Result)
		}
		first.start()
		f.agree()
	})
}

func TestTaskWaitsForAModelAndCanBePinned(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		a.host.think, b.host.think = false, false
		done := func(ctx context.Context, r *Run) { _ = r.Finish(TaskDone, "") }
		a.host.carry, b.host.carry = done, done
		task, err := a.Give(f.contour, Task{Title: "think"})
		if err != nil {
			t.Fatal(err)
		}
		pinned, err := a.Give(f.contour, Task{Title: "only here", On: a.ID()})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Minute)
		if d, _ := a.TaskOf(f.contour, task.ID); d.State != "waiting" {
			t.Fatalf("taken without a model: %+v", d)
		}
		b.host.mu.Lock()
		b.host.think = true
		b.host.mu.Unlock()
		f.eventually("b does it", func() bool { d, _ := a.TaskOf(f.contour, task.ID); return d.State == TaskDone && d.Holder == b.ID() })
		time.Sleep(5 * time.Minute)
		if d, _ := a.TaskOf(f.contour, pinned.ID); d.State != "waiting" {
			t.Fatalf("a pinned task moved: %+v", d)
		}
		if err := a.Cancel(f.contour, pinned.ID, "not needed"); err != nil {
			t.Fatal(err)
		}
		f.eventually("cancelled", func() bool { d, _ := b.TaskOf(f.contour, pinned.ID); return d.State == TaskCancelled })
	})
}

func TestLeftDeviceComesBackAsNew(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		wantState(t, f.act(a, b, "", "", callOf("add", "file", "1")), StateOK)
		f.agree()
		if err := b.Leave(f.contour); err != nil {
			t.Fatal(err)
		}
		if len(b.Contours()) != 0 {
			t.Fatal("still there")
		}
		if err := a.Expel(f.contour, b.ID()); err != nil {
			t.Fatal(err)
		}
		f.admit(a, b, AllRights)
		f.agree()
		if o, _ := a.Overview(f.contour); len(o.Nodes) != 2 {
			t.Fatalf("%d nodes", len(o.Nodes))
		}
		i := f.act(a, b, "", "", callOf("add", "file", "2"))
		if i.State == StateNews {
			i = f.act(a, b, "", "", callOf("add", "file", "2"))
		}
		wantState(t, i, StateOK)
		f.agree()
	})
}

// Somebody asks again on the same connection. The answer to the first request
// does not end the second one.
func TestAnswerBelongsToItsJoinRequest(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a)
		ask := func(count int) JoinRequest {
			t.Helper()
			text, _, err := a.Invite(f.contour, []string{"a:1"})
			if err != nil {
				t.Fatal(err)
			}
			known := a.JoinRequests()
			if _, err := b.Join(text, "b", "", true); err != nil {
				t.Fatal(err)
			}
			f.eventually("the request", func() bool { return len(a.JoinRequests()) == count })
			for _, r := range a.JoinRequests() {
				if !slices.Contains(known, r) {
					return r
				}
			}
			t.Fatal("no new request")
			return JoinRequest{}
		}
		first := ask(1)
		b.CancelJoin(f.contour)
		time.Sleep(time.Second)
		second := ask(2)
		if err := a.Refuse(first.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if s := b.joinState(f.contour); s.State != "waiting" {
			t.Fatalf("the second request is %s: %s", s.State, s.Error)
		}
		if err := a.Admit(second.ID, AllRights, false); err != nil {
			t.Fatal(err)
		}
		f.eventually("b is inside", func() bool { return b.joinState(f.contour).State == "joined" })
	})
}

// Who joins decides whether the others may act on its device.
func TestJoiningDeviceDecidesWhoActsOnIt(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a)
		text, _, err := a.Invite(f.contour, []string{"a:1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Join(text, "b", "", false); err != nil {
			t.Fatal(err)
		}
		f.eventually("the request", func() bool { return len(a.JoinRequests()) == 1 })
		if err := a.Admit(a.JoinRequests()[0].ID, AllRights, false); err != nil {
			t.Fatal(err)
		}
		f.eventually("b is inside", func() bool { return b.joinState(f.contour).State == "joined" })
		wantState(t, f.order(a, b, callOf("send", "mail", "1")), StateDenied)
		wantState(t, f.order(b, a, callOf("send", "mail", "2")), StateOK)
		if err := b.Accept(f.contour, true); err != nil {
			t.Fatal(err)
		}
		f.eventually("a hears of it", func() bool { o, _ := a.Overview(f.contour); return len(o.Open) == 0 })
		wantState(t, f.order(a, b, callOf("send", "mail", "3")), StateOK)
	})
}

// A keeper of an earlier version does not say which request it answers.
func TestAnswerOfAnEarlierKeeperIsHeard(t *testing.T) {
	l := &link{joining: map[string]chan message{}}
	answers, done := l.expectJoin("j1")
	l.answerJoin(message{T: "refused", Req: "j0"})
	l.answerJoin(message{T: "code", Req: "j1"})
	l.answerJoin(message{T: "joined"})
	done()
	l.answerJoin(message{T: "refused", Req: "j1"})
	if len(answers) != 2 || (<-answers).T != "code" || (<-answers).T != "joined" {
		t.Fatal("the answers are mixed up")
	}
}

// A person who waits longer than the invitation is valid lets nobody in who has
// given up.
func TestRequestEndsWithItsInvitation(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a)
		text, _, err := a.Invite(f.contour, []string{"a:1"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.Join(text, "b", "", true); err != nil {
			t.Fatal(err)
		}
		f.eventually("b waits", func() bool { return len(a.JoinRequests()) == 1 })
		id := a.JoinRequests()[0].ID
		time.Sleep(inviteTTL + time.Second)
		if err := a.Admit(id, AllRights, false); err == nil || len(a.JoinRequests()) != 0 {
			t.Fatalf("an old request is still open: %v", err)
		}
		if s := b.joinState(f.contour); s.State != "failed" {
			t.Fatalf("b is %s", s.State)
		}
	})
}
