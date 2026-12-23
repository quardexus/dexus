// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fullDisk(full *atomic.Bool) func(*Options) {
	return func(o *Options) {
		power := o.fail
		o.fail = func() error {
			if full.Load() {
				return errors.New("no space left on device")
			}
			return power()
		}
	}
}

// One refused write must not cost a record: the neighbour offers it again.
func TestRecordTheDiskRefusedComesAgain(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		var full atomic.Bool
		a, b := f.device("a"), f.device("b", fullDisk(&full))
		f.join(a, b)
		f.agree()
		full.Store(true)
		i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("add", "file", "x")}, false)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(3 * time.Second)
		full.Store(false)
		f.within(30*time.Second, "the order is done", func() bool { return a.stateOf(f.contour, i.ID) == StateOK })
	})
}

func TestExpulsionTheDiskRefusedComesAgain(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		var locked atomic.Bool
		a, c := f.device("a"), f.device("c")
		b := f.device("b", func(o *Options) {
			o.Protect = func(raw []byte) ([]byte, error) {
				if locked.Load() {
					return nil, errors.New("access is denied")
				}
				return raw, nil
			}
		})
		f.join(a, b, c)
		if err := c.AddLink("b:1"); err != nil {
			t.Fatal(err)
		}
		f.eventually("c is connected to b", func() bool { return c.direct(b) })
		f.agree()
		f.net.set("a", "c", false)
		locked.Store(true)
		if err := a.Expel(f.contour, c.ID()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		if _, _, names := b.bookOf(f.contour); names != "acb" {
			t.Fatalf("the test did not refuse the write: %q", names)
		}
		locked.Store(false)
		f.within(30*time.Second, "b knows of the expulsion", func() bool { _, _, names := b.bookOf(f.contour); return names == "ab" })
	})
}

// rawLink is a modified member: it says what the test wants.
func (f *fixture) rawLink(from, to *device, hear func(*link, message)) *link {
	f.t.Helper()
	raw, err := f.net.dial(from.name)(context.Background(), to.name+":1")
	if err != nil {
		f.t.Fatal(err)
	}
	l, err := from.Node.open(context.Background(), raw, "", to.ID(), true)
	if err != nil {
		f.t.Fatal(err)
	}
	f.raw = append(f.raw, l)
	go l.writeLoop()
	go func() {
		for {
			m, err := l.receive(time.Hour)
			if err != nil {
				return
			}
			hear(l, m)
		}
	}()
	rev, head, _ := to.bookOf(f.contour)
	l.send(message{T: "hello", Books: map[string]place{f.contour: {rev, head}}})
	go func() {
		for l.alive() {
			l.send(message{T: "beat", Contour: f.contour, Beats: map[NodeID]uint64{from.ID(): uint64(time.Now().UnixMilli())}})
			time.Sleep(2 * time.Second)
		}
	}()
	time.Sleep(time.Second)
	return l
}

func (d *device) ownFeed(contour string) string {
	c, _ := d.Node.contour(contour)
	return c.own.String()
}

// A neighbour that promises records and does not give them holds up nobody
// who has them, and is not asked in a busy loop.
func TestEmptyPromisesHoldUpNobody(t *testing.T) {
	for name, answer := range map[string]func(l *link, contour string){
		"silent": func(*link, string) {},
		"done":   func(l *link, contour string) { l.send(message{T: "recs", Contour: contour, Done: true}) },
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T, f *fixture) {
				a, b, c := f.device("a"), f.device("b"), f.device("c")
				f.join(a, b)
				f.agreeOn(a, b)
				f.admit(a, c, []string{RightCompute}) // it carries the records and cannot read them
				f.sameBook(a, b, c)
				f.net.set("a", "c", false)
				var asked atomic.Int64
				l := f.rawLink(c, b, func(l *link, m message) {
					if m.T == "want" {
						asked.Add(1)
						answer(l, f.contour)
					}
				})
				feed := a.ownFeed(f.contour)
				l.send(message{T: "heads", Contour: f.contour, Heads: map[string]uint64{feed: 1 << 40}})
				time.Sleep(time.Second)
				i, err := a.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "1")}, false)
				if err != nil {
					t.Fatal(err)
				}
				f.within(30*time.Second, "the order is done", func() bool { return a.stateOf(f.contour, i.ID) == StateOK })
				time.Sleep(10 * time.Minute)
				if n := asked.Load(); n == 0 || n > 3 {
					t.Fatalf("the neighbour was asked %d times for one promise", n)
				}
			})
		})
	}
}

// A neighbour may not fill the memory with names of feeds.
func TestFeedsOfStrangersAreNotRemembered(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b)
		f.admit(a, c, []string{RightCompute})
		f.sameBook(a, b, c)
		f.net.set("a", "c", false)
		l := f.rawLink(c, b, func(*link, message) {})
		stranger := f.device("x")
		for range 4 {
			heads := map[string]uint64{}
			for range 30_000 {
				heads[string(c.ID())+"/"+randomID("l")] = 1
				heads[string(stranger.ID())+"/"+randomID("l")] = 1
			}
			l.send(message{T: "heads", Contour: f.contour, Heads: heads})
			time.Sleep(time.Second)
		}
		bc, _ := b.Node.contour(f.contour)
		bc.mu.Lock()
		defer bc.mu.Unlock()
		for l, offers := range bc.offers {
			if l.peer != c.ID() {
				continue
			}
			if len(offers) > maxOffers {
				t.Errorf("%d feeds of one neighbour are remembered", len(offers))
			}
			for feed := range offers {
				if feed.Author == stranger.ID() {
					t.Fatal("a feed of nobody is remembered")
				}
			}
		}
	})
}

// One stored record that cannot be read keeps nothing else back and does not
// make two devices go round and round.
func TestUnreadableRecordIsNotAskedForWithoutAPause(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		var logged atomic.Int64
		a := f.device("a", func(o *Options) {
			log := o.Log
			o.Log = func(format string, args ...any) {
				if strings.Contains(fmt.Sprintf(format, args...), "stored record") && logged.Add(1) > 3 {
					return
				}
				log(format, args...)
			}
		})
		b, c := f.device("b"), f.device("c")
		f.join(a, b, c)
		f.agree()
		b.stop()
		for range 5 {
			if _, err := a.Give(f.contour, Task{Title: "t", Text: strings.Repeat("x", 100<<10), On: c.ID()}); err != nil {
				t.Fatal(err)
			}
		}
		ac, _ := a.Node.contour(f.contour)
		ac.mu.Lock()
		feed := ac.j.feeds[ac.own]
		at, path := feed.at[len(feed.at)-5], feed.path
		ac.mu.Unlock()
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteAt([]byte("damaged"), at); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		b.start()
		if _, err := c.Order(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("send", "mail", "1")}, false); err != nil {
			t.Fatal(err)
		}
		f.eventually("records of the others come through", func() bool { return f.sent("mail/1") == 1 })
		bc, _ := b.Node.contour(f.contour)
		bc.mu.Lock()
		have, want := bc.j.length(ac.own), uint64(len(feed.at)-5)
		bc.mu.Unlock()
		if have != want {
			t.Fatalf("%d records before the damaged one came, want %d", have, want)
		}
		time.Sleep(10 * time.Minute)
		if n := logged.Load(); n == 0 || n > 70 {
			t.Fatalf("%d attempts in ten minutes", n)
		}
	})
}

// A long history comes in many portions. None of them waits for a greeting.
func TestLongHistoryComesWithoutPauses(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.stop()
		for range 12 { // every start opens a feed
			for range 4 {
				if _, err := a.Give(f.contour, Task{Title: "t", Text: strings.Repeat("x", 150<<10), On: b.ID()}); err != nil {
					t.Fatal(err)
				}
			}
			a.stop()
			a.start()
		}
		b.start()
		f.eventually("the link is up", func() bool { return b.direct(a) })
		since := time.Now()
		f.agree()
		if took := time.Since(since); took > b.o.Patience/2 {
			t.Fatalf("7 MB took %v", took)
		}
	})
}

// A device that left and joined again over the same connection is heard at once.
func TestDeviceIsHeardAfterItJoinedAgain(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		if err := c.AddLink("b:1"); err != nil {
			t.Fatal(err)
		}
		f.eventually("c is connected to b", func() bool { return c.direct(b) })
		if err := b.Leave(f.contour); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second)
		if a.sees(f.contour, b.ID()) || c.sees(f.contour, b.ID()) {
			t.Fatal("the device is gone and still shown as online")
		}
		f.again(a, b)
		f.within(5*time.Second, "all see each other", func() bool {
			return a.sees(f.contour, b.ID()) && b.sees(f.contour, a.ID()) && c.sees(f.contour, b.ID()) && b.sees(f.contour, c.ID())
		})
		wantState(t, f.act(a, b, "", "", callOf("send", "mail", "new")), StateOK)
		wantState(t, f.act(b, c, "", "", callOf("send", "mail", "back")), StateOK)
	})
}

// A clock that was ahead and is put right does not make a device invisible.
func TestClockThatWentBackHidesNobody(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.Node.mu.Lock()
		b.Node.beat = uint64(time.Now().Add(3 * time.Hour).UnixMilli()) // what a clock three hours ahead gives
		b.Node.mu.Unlock()
		time.Sleep(10 * time.Second)
		b.stop()
		time.Sleep(20 * time.Second)
		b.start()
		f.within(10*time.Second, "b is online again", func() bool { return a.sees(f.contour, b.ID()) })
	})
}

// Connections that do not introduce themselves cost little and end with the node.
func TestSilentConnectionsAreLimited(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, x := f.device("a"), f.device("x")
		b := f.device("b")
		f.join(a, b)
		open := func() *link {
			raw, err := f.net.dial("x")(context.Background(), "a:1")
			if err != nil {
				return nil
			}
			l, err := x.Node.open(context.Background(), raw, "", a.ID(), true)
			if err != nil {
				return nil
			}
			return l
		}
		big := open()
		if _, err := big.conn.Write([]byte{0, 0x3f, 0xff, 0xf0, 0, 0, 0, 0}); err != nil { // announces 4 MB
			t.Fatal(err)
		}
		f.within(2*time.Second, "a long introduction is refused", func() bool { _, err := big.receive(time.Second); return err != nil })
		got := 0
		for range maxArriving + 20 {
			if open() != nil {
				got++
			}
		}
		if got != maxArriving {
			t.Fatalf("%d silent connections are open", got)
		}
		time.Sleep(handshakeTimeout + time.Second)
		if open() == nil {
			t.Fatal("silent connections are never closed")
		}
		since := time.Now()
		a.stop()
		a.dead.Store(true)
		if took := time.Since(since); took > time.Second {
			t.Fatalf("closing took %v", took)
		}
	})
}

// Thousands of addresses of one device are not dialled.
func TestAddressesOfADeviceAreLimited(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(a, b, c)
		if err := a.Configure(f.contour, "", LinksSticky); err != nil {
			t.Fatal(err)
		}
		f.sameBook(a, b, c)
		f.net.set("b", "c", false)
		list := []string{}
		for k := range 5000 {
			list = append(list, fmt.Sprintf("%05x:1", k))
		}
		c.forge(f.contour, 99, kindAddresses, addresses{list, time.Now().Add(time.Hour).UnixMilli()})
		time.Sleep(10 * time.Second)
		if n := len(b.Node.targets()); n > maxAddresses+3 {
			t.Fatalf("%d addresses are tried", n)
		}
	})
}
