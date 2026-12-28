// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// wordy makes the answers of a device long, as those of real tools are: they
// come back in portions, long after the orders.
func wordy(d *device) {
	long, _ := json.Marshal(strings.Repeat("x", 60<<10))
	d.host.override(func(call Call) *Outcome {
		a := d.host.args(call)
		d.host.w.mu.Lock()
		d.host.w.outside[a.Res+"/"+a.Item]++
		d.host.w.mu.Unlock()
		return &Outcome{Result: long}
	})
}

func (f *fixture) finished(from, to *device, n int) {
	f.t.Helper()
	for k := range n {
		wantState(f.t, f.act(from, to, "", "", callOf("send", "mail", fmt.Sprint(k))), StateOK)
	}
	f.agree()
}

// onceEach fails if an order was done again, or is in doubt although the
// others know its answer.
func (f *fixture) onceEach(n int) {
	f.t.Helper()
	time.Sleep(3 * time.Minute)
	for k := range n {
		if times := f.sent(fmt.Sprint("mail/", k)); times != 1 {
			f.t.Errorf("order %d was done %d times", k, times)
		}
	}
	f.agree()
	o, err := f.devices[0].Overview(f.contour)
	if err != nil || len(o.Open) != 0 || len(o.Recent) != n {
		f.t.Fatalf("%v, %d open, %d answered\n%s", err, len(o.Open), len(o.Recent), f.dump())
	}
	for _, i := range o.Recent {
		wantState(f.t, i, StateOK)
	}
}

func (f *fixture) again(keeper, d *device) {
	f.t.Helper()
	text, _, err := keeper.Invite(f.contour, []string{keeper.name + ":1"})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := d.Join(text, d.name, "", true); err != nil {
		f.t.Fatal(err)
	}
	f.eventually(d.name+" is back", func() bool { return d.joinState(f.contour).State == "joined" })
}

// A device that lost its own records and does not know it learns it from the
// others before it does anything.
func TestLostRecordsAreBroughtBackBeforeActing(t *testing.T) {
	const orders = 10
	for name, lose := range map[string]func(t *testing.T, f *fixture, a, b *device){
		"left and joined again at once": func(t *testing.T, f *fixture, a, b *device) {
			f.finished(a, b, orders)
			if err := b.Leave(f.contour); err != nil {
				t.Fatal(err)
			}
			f.again(a, b)
		},
		"left, joined again and started anew": func(t *testing.T, f *fixture, a, b *device) {
			f.finished(a, b, orders)
			if err := b.Leave(f.contour); err != nil {
				t.Fatal(err)
			}
			f.again(a, b)
			b.stop()
			b.start()
		},
		"removed and let in again": func(t *testing.T, f *fixture, a, b *device) {
			f.finished(a, b, orders)
			time.Sleep(time.Hour)
			if err := errors.Join(b.Leave(f.contour), a.Expel(f.contour, b.ID())); err != nil {
				t.Fatal(err)
			}
			f.admit(a, b, AllRights)
		},
		"removed before it left and let in again": func(t *testing.T, f *fixture, a, b *device) {
			f.finished(a, b, orders)
			if err := errors.Join(a.Expel(f.contour, b.ID()), b.Leave(f.contour)); err != nil {
				t.Fatal(err)
			}
			f.admit(a, b, AllRights)
		},
		"the whole disk went back": func(t *testing.T, f *fixture, a, b *device) {
			b.stop()
			old := b.snapshot()
			b.start()
			f.finished(a, b, orders)
			b.stop()
			b.restore(old)
			if err := os.RemoveAll(b.dir + "-marks"); err != nil {
				t.Fatal(err)
			}
			b.start()
		},
	} {
		t.Run(strings.ReplaceAll(name, " ", "-"), func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T, f *fixture) {
				a, b := f.device("a"), f.device("b")
				wordy(b)
				f.join(a, b)
				f.agree()
				lose(t, f, a, b)
				f.onceEach(orders)
			})
		})
	}
}

func TestFounderThatLeftComesBack(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		wordy(a)
		f.join(a, b)
		f.finished(b, a, 10)
		if err := a.Hand(f.contour, b.ID()); err != nil {
			t.Fatal(err)
		}
		f.agree()
		time.Sleep(time.Hour)
		if err := errors.Join(a.Leave(f.contour), b.Expel(f.contour, a.ID())); err != nil {
			t.Fatal(err)
		}
		f.admit(b, a, AllRights)
		f.onceEach(10)
	})
}

// What nobody remembers any more is in doubt, not done again. A device knows
// that it was there by its mark, or by the list of devices.
func TestDeviceThatLeftKnowsItWasThere(t *testing.T) {
	for _, test := range []struct {
		name    string
		mark    bool
		founder bool
	}{{"by its mark", true, false}, {"by the list", false, false}, {"as the founder", false, true}} {
		t.Run(strings.ReplaceAll(test.name, " ", "-"), func(t *testing.T) {
			inBubble(t, func(t *testing.T, f *fixture) {
				a, b := f.device("a"), f.device("b")
				if test.founder {
					f.join(b, a)
					if err := b.Hand(f.contour, a.ID()); err != nil {
						t.Fatal(err)
					}
					f.sameBook(a, b)
					if err := a.AddLink("b:1"); err != nil {
						t.Fatal(err)
					}
				} else {
					f.join(a, b)
				}
				b.host.watch(func(Call) { f.net.set("a", "b", false) }) // neither the start nor the answer reaches a
				i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "0")}, false)
				if err != nil {
					t.Fatal(err)
				}
				f.eventually("done", func() bool { return f.sent("mail/0") == 1 })
				time.Sleep(time.Second)
				b.host.watch(nil)
				if err := b.Leave(f.contour); err != nil {
					t.Fatal(err)
				}
				f.net.set("a", "b", true)
				if test.mark {
					f.again(a, b)
				} else {
					if err := errors.Join(os.RemoveAll(b.dir+"-marks"), a.Expel(f.contour, b.ID())); err != nil {
						t.Fatal(err)
					}
					f.admit(a, b, AllRights)
				}
				f.eventually("the order is in doubt", func() bool { return a.stateOf(f.contour, i.ID) == StateUnknown })
				time.Sleep(5 * time.Minute)
				if f.sent("mail/0") != 1 {
					t.Fatalf("done %d times", f.sent("mail/0"))
				}
			})
		})
	}
}

// The word that the records are lost counts once it is written down.
func TestLossThatCannotBeWrittenDownIsNotAccepted(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		var full atomic.Bool
		a := f.device("a")
		b := f.device("b", func(o *Options) {
			power := o.fail
			o.fail = func() error {
				if full.Load() {
					return errors.New("no space left on device")
				}
				return power()
			}
		})
		f.join(a, b)
		b.stop()
		old := b.snapshot()
		b.start()
		f.finished(a, b, 1)
		b.stop()
		b.restore(old)
		f.net.set("a", "b", false)
		b.start()
		behind := func() uint64 { o, _ := b.Overview(f.contour); return o.Behind }
		lost := behind()
		full.Store(true)
		if err := b.AcceptLoss(f.contour); lost == 0 || err == nil || behind() != lost {
			t.Fatalf("%d records are lost, then %d: %v", lost, behind(), err)
		}
		full.Store(false)
		if err := b.AcceptLoss(f.contour); err != nil || behind() != 0 {
			t.Fatalf("%d records are lost: %v", behind(), err)
		}
		b.stop()
		b.start()
		if behind() != 0 {
			t.Fatal("the word did not outlive a restart")
		}
	})
}

func (d *device) stateOf(contour, order string) string {
	c, err := d.Node.contour(contour)
	if err != nil {
		return err.Error()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	i := c.v.intents[order]
	if i == nil || !i.known {
		return ""
	}
	return i.state()
}

func (d *device) bookOf(contour string) (rev uint64, head string, names string) {
	c, err := d.Node.contour(contour)
	if err != nil {
		return 0, "", err.Error()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range d.f.devices {
		if _, ok := c.m.Active[x.ID()]; ok {
			names += x.name
		}
	}
	return c.m.Rev, c.m.Head, names
}

// sameBook waits until some devices have the same list of devices.
func (f *fixture) sameBook(list ...*device) {
	f.t.Helper()
	f.eventually("one list of devices", func() bool {
		_, first, _ := list[0].bookOf(f.contour)
		for _, d := range list {
			if _, head, _ := d.bookOf(f.contour); head != first {
				return false
			}
		}
		return true
	})
}

// A keeper brought back from an old copy of its folder knows that the list of
// devices went on without it.
func TestKeeperFromAnOldCopyWaitsForTheNewerList(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b)
		a.stop()
		old := a.snapshot()
		a.start()
		f.admit(a, c, AllRights)
		f.sameBook(a, b, c)
		a.stop()
		a.restore(old)
		f.net.set("a", "b", false)
		f.net.set("a", "c", false)
		a.start()
		if err := a.Expel(f.contour, b.ID()); err == nil {
			t.Fatal("the keeper changed a list it knows to be old")
		}
		f.net.set("a", "b", true)
		f.eventually("the list came back", func() bool { _, _, names := a.bookOf(f.contour); return names == "abc" })
		if err := a.Expel(f.contour, c.ID()); err != nil {
			t.Fatal(err)
		}
	})
}

// If the mark went back too, the keeper writes a second history of the list.
// The devices agree on one of them and go on; a person learns what was undone.
func TestTwoListsOfDevicesBecomeOne(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c, d := f.device("a"), f.device("b"), f.device("c"), f.device("d")
		f.join(a, b)
		a.stop()
		old := a.snapshot()
		a.start()
		f.admit(a, c, AllRights)
		if err := a.Configure(f.contour, "Our home", ""); err != nil {
			t.Fatal(err)
		}
		f.sameBook(a, b, c)
		a.stop()
		a.restore(old)
		if err := os.RemoveAll(a.dir + "-marks"); err != nil {
			t.Fatal(err)
		}
		f.net.set("a", "b", false)
		f.net.set("a", "c", false)
		a.start()
		f.admit(a, d, AllRights) // entry 3 of its own
		wantState(t, f.act(a, a, "", "", callOf("send", "mail", "apart")), StateOK)
		f.net.set("a", "b", true)
		f.net.set("a", "c", true)
		f.eventually("the keeper took the longer list", func() bool { _, _, names := a.bookOf(f.contour); return names == "abc" })
		f.agreeOn(a, b, c) // also about what was written under the other list
		wantState(t, f.act(a, b, "", "", callOf("send", "mail", "1")), StateOK)
		wantState(t, f.act(b, a, "", "", callOf("send", "mail", "2")), StateOK)
		faults := func() string { o, _ := b.Overview(f.contour); return fmt.Sprint(o.Faults) }
		f.eventually("b shows what happened to a", func() bool { return strings.Contains(faults(), "Those changes are undone") })
		// What a wrote meanwhile stays readable for it, and is not done again.
		a.stop()
		a.start()
		time.Sleep(time.Minute)
		if f.sent("mail/apart") != 1 {
			t.Fatalf("done %d times", f.sent("mail/apart"))
		}
		if o, _ := a.Overview(f.contour); len(o.Open) != 0 {
			t.Fatalf("open: %+v", o.Open)
		}
		// The device let in on the lost list is let in again; that also ends the warning.
		if err := d.Leave(f.contour); err != nil {
			t.Fatal(err)
		}
		f.admit(a, d, AllRights)
		f.sameBook(a, b, c, d)
		f.eventually("the warning is gone", func() bool { return faults() == "[]" })
	})
}

// Only the keeper lets others in and removes them, and nobody could let it in
// again.
func TestKeeperDoesNotLeaveTheOthersBehind(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		if err := a.Leave(f.contour); err == nil || !strings.Contains(err.Error(), "keeper first") {
			t.Fatalf("the keeper left: %v", err)
		}
		f.net.set("a", "b", false)
		time.Sleep(time.Second)
		if err := a.Hand(f.contour, b.ID()); err != nil {
			t.Fatal(err)
		}
		if err := a.Leave(f.contour); err == nil || !strings.Contains(err.Error(), "connected") {
			t.Fatalf("it left before anybody could hear of the new keeper: %v", err)
		}
		f.net.set("a", "b", true)
		f.sameBook(a, b)
		if err := a.Leave(f.contour); err != nil {
			t.Fatal(err)
		}
		if err := b.Expel(f.contour, a.ID()); err != nil {
			t.Fatal(err)
		}
		if err := b.Leave(f.contour); err != nil {
			t.Fatalf("the last device cannot leave: %v", err)
		}
	})
}

// A removed former keeper can still sign what belongs before the handover. Its
// own list frightens nobody.
func TestListOfARemovedKeeperIsNoWarning(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		ac, _ := a.Node.contour(f.contour)
		ac.mu.Lock()
		before := ac.m.clone()
		ac.mu.Unlock()
		if err := a.Hand(f.contour, b.ID()); err != nil {
			t.Fatal(err)
		}
		f.sameBook(a, b, c)
		e := before.draft(a.ID(), "keeper")
		e.Keeper = c.ID()
		raw, _ := json.Marshal(e)
		doc, err := signRaw(NewSigner(a.key), membersContext, raw)
		if err != nil {
			t.Fatal(err)
		}
		made := append(slices.Clone(before.book), doc)
		faults := func(d *device) (n int) {
			o, _ := d.Overview(f.contour)
			for _, fault := range o.Faults {
				if fault.Source == "membership" {
					n++
				}
			}
			return n
		}
		bc, _ := b.Node.contour(f.contour)
		if _, _, err := bc.learn(a.ID(), made); err != nil {
			t.Fatal(err)
		}
		if faults(b) != 1 {
			t.Fatal("a member with another list is not reported")
		}
		if err := b.Expel(f.contour, a.ID()); err != nil {
			t.Fatal(err)
		}
		if faults(b) != 0 {
			t.Fatal("the warning stays although the device is gone")
		}
		if _, _, err := bc.learn(a.ID(), made); err != nil {
			t.Fatal(err)
		}
		if faults(b) != 0 {
			t.Fatal("a removed device frightens the others")
		}
	})
}

// The name of the device that founded a contour is checked like the others.
func TestFounderIsCheckedLikeTheOthers(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a := f.device("a")
		for name, change := range map[string]func(*Member){
			"name":   func(m *Member) { m.Name = "one\ntwo" },
			"rights": func(m *Member) { m.Rights = []string{"everything"} },
			"key":    func(m *Member) { m.Box = m.Box[:8] },
			"none":   func(*Member) {},
		} {
			me := Member{ID: a.ID(), Name: "a", Box: make([]byte, 32), Rights: AllRights}
			change(&me)
			raw, _ := json.Marshal(entry{V: 1, Rev: 1, Op: "found", By: a.ID(), Name: "Home", Member: &me, Epoch: 1})
			doc, err := signRaw(NewSigner(a.key), membersContext, raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := foundMembers(doc); (err == nil) != (name == "none") {
				t.Errorf("a wrong %s: %v", name, err)
			}
		}
	})
}

// A former keeper has the key the old entries were signed with. It must not
// take the contour back by writing another history.
func TestFormerKeeperCannotTakeTheContourBack(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		a.stop()
		old := a.snapshot()
		a.start()
		if err := a.Hand(f.contour, b.ID()); err != nil {
			t.Fatal(err)
		}
		f.sameBook(a, b, c)
		a.stop()
		a.restore(old)
		if err := os.RemoveAll(a.dir + "-marks"); err != nil {
			t.Fatal(err)
		}
		f.net.set("a", "b", false)
		f.net.set("a", "c", false)
		a.start()
		for k := range 5 {
			if err := a.Configure(f.contour, fmt.Sprint("mine ", k), ""); err != nil {
				t.Fatal(err)
			}
		}
		rev, head, _ := b.bookOf(f.contour)
		if err := b.AddLink("c:1"); err != nil {
			t.Fatal(err)
		}
		f.net.set("a", "b", true)
		f.net.set("a", "c", true)
		f.eventually("the former keeper takes the handed list", func() bool { r, h, _ := a.bookOf(f.contour); return r == rev && h == head })
		for _, d := range []*device{b, c} {
			if r, h, _ := d.bookOf(f.contour); r != rev || h != head {
				t.Fatalf("%s gave up its list", d.name)
			}
		}
		if err := a.Configure(f.contour, "mine", ""); err == nil {
			t.Fatal("it still changes the list")
		}
	})
}

// A copy of a folder somebody made next to the original is not a contour.
func TestCopyOfAFolderIsNotUsed(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b)
		a.stop()
		dir := filepath.Join(a.dir, f.contour)
		if err := os.CopyFS(dir+".bak", os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
		a.start()
		f.admit(a, c, AllRights)
		a.stop()
		a.start()
		if _, _, names := a.bookOf(f.contour); names != "abc" || len(a.Contours()) != 1 {
			t.Fatalf("members %q in %d contours", names, len(a.Contours()))
		}
	})
}

// Somebody outside gets nothing out of the comparison of two lists, and
// nonsense in place of an entry is only refused.
func TestListIsComparedOnlyWithItsMembers(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, x := f.device("a"), f.device("b"), f.device("x")
		f.join(a, b)
		a.stop()
		old := a.snapshot()
		a.start()
		if err := a.Hand(f.contour, b.ID()); err != nil {
			t.Fatal(err)
		}
		f.sameBook(a, b)
		// The former keeper writes a list of its own and is removed by the new one.
		a.stop()
		a.restore(old)
		if err := os.RemoveAll(a.dir + "-marks"); err != nil {
			t.Fatal(err)
		}
		f.net.set("a", "b", false)
		a.start()
		if err := a.Configure(f.contour, "mine", ""); err != nil {
			t.Fatal(err)
		}
		ac, _ := a.Node.contour(f.contour)
		bc, _ := b.Node.contour(f.contour)
		if err := b.Expel(f.contour, a.ID()); err != nil {
			t.Fatal(err)
		}
		if err := b.Configure(f.contour, "not for a", ""); err != nil {
			t.Fatal(err)
		}
		whole := slices.Clone(ac.m.book)
		if _, answer, err := bc.learn(x.ID(), whole); err != nil || answer != nil {
			t.Fatalf("a stranger was answered: %+v %v", answer, err)
		}
		_, answer, err := bc.learn(a.ID(), whole)
		if err != nil || answer == nil {
			t.Fatalf("the removed device was not told: %v", err)
		}
		for _, doc := range answer.Docs {
			if e, _ := parseEntry(doc); e.Name == "not for a" {
				t.Fatal("the removed device reads what came after it")
			}
		}
		raw, _ := json.Marshal(entry{V: 1, Contour: f.contour, Op: "policy", By: a.ID()})
		doc, err := signRaw(a.o.Signer, membersContext, raw)
		if err != nil {
			t.Fatal(err)
		}
		if changed, _, err := bc.learn(a.ID(), []signed{doc}); err == nil || changed {
			t.Fatal("an entry without a number was taken")
		}
	})
}
