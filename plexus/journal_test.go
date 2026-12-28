// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type writer struct {
	t      *testing.T
	signer Signer
	id     feedID
	key    []byte
	seq    uint64
	prev   string
	start  uint64
}

func newWriter(t *testing.T, seed byte) *writer {
	s := NewSigner(ed25519.NewKeyFromSeed(slices.Repeat([]byte{seed}, 32)))
	return &writer{t: t, signer: s, id: feedID{IDOf(s.Public()), "l" + string(slices.Repeat([]byte{'0' + seed}, 20))}, key: make([]byte, keySize)}
}

func (w *writer) next(kind string, data any) (header, record) {
	w.t.Helper()
	w.seq++
	h := header{V: 1, Contour: "c", Author: w.id.Author, Launch: w.id.Launch, Seq: w.seq, Prev: w.prev, Start: w.start, Epoch: 1, At: int64(w.seq)}
	r, err := newRecord(w.signer, h, w.key, kind, data)
	if err != nil {
		w.t.Fatal(err)
	}
	if h, err = r.check("c"); err != nil {
		w.t.Fatal(err)
	}
	w.prev = r.Head.hash()
	return h, r
}

func openTestJournal(t *testing.T, dir string) (*journal, int) {
	t.Helper()
	count := 0
	j, err := openJournal(dir, "c", t.Logf, func(header, record) { count++ })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.close() })
	return j, count
}

func fill(t *testing.T, j *journal, w *writer, n int) {
	t.Helper()
	for range n {
		h, r := w.next(kindFault, Fault{ID: randomID("f"), Text: "x"})
		if err := j.append(h, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.flush(); err != nil {
		t.Fatal(err)
	}
}

func TestJournalSurvivesATornAndADamagedTail(t *testing.T) {
	for name, damage := range map[string]func([]byte) []byte{
		"torn":     func(b []byte) []byte { return b[:len(b)-7] },
		"no end":   func(b []byte) []byte { return b[:len(b)-1] },
		"garbage":  func(b []byte) []byte { return append(b, "{\"h\":garbage}\n"...) },
		"zeros":    func(b []byte) []byte { return append(b, make([]byte, 4096)...) },
		"bit flip": func(b []byte) []byte { b[len(b)-40] ^= 1; return b },
	} {
		t.Run(name, func(t *testing.T) {
			dir, w := t.TempDir(), newWriter(t, 1)
			j, _ := openTestJournal(t, dir)
			fill(t, j, w, 5)
			if err := j.close(); err != nil {
				t.Fatal(err)
			}
			path := feedPath(dir, w.id)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, damage(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			again, count := openTestJournal(t, dir)
			want := 4
			if name == "garbage" || name == "zeros" {
				want = 5
			}
			if count != want || again.length(w.id) != uint64(want) {
				t.Fatalf("%d records are left, want %d", count, want)
			}
			// The feed goes on from what is left, and the next start reads it all.
			records, err := again.read(w.id, uint64(want), uint64(want), 1)
			if err != nil || len(records) != 1 {
				t.Fatalf("%v, %v", records, err)
			}
			w.seq, w.prev = uint64(want), records[0].Head.hash()
			fill(t, again, w, 2)
			if err := again.close(); err != nil {
				t.Fatal(err)
			}
			if _, count = openTestJournal(t, dir); count != want+2 {
				t.Fatalf("%d records after going on, want %d", count, want+2)
			}
		})
	}
}

// What follows a damaged record may exist nowhere else.
func TestDamageInTheMiddleKeepsTheFile(t *testing.T) {
	dir, w := t.TempDir(), newWriter(t, 1)
	j, _ := openTestJournal(t, dir)
	fill(t, j, w, 9)
	at := j.feeds[w.id].at[2]
	if err := j.close(); err != nil {
		t.Fatal(err)
	}
	path := feedPath(dir, w.id)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[at+40] ^= 1
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		again, count := openTestJournal(t, dir)
		if count != 2 || again.length(w.id) != 2 {
			t.Fatalf("%d records are left, want 2", count)
		}
		if err := again.close(); err != nil {
			t.Fatal(err)
		}
		kept, err := filepath.Glob(filepath.Join(dir, "*.damaged"))
		if err != nil || len(kept) != 1 {
			t.Fatalf("kept: %v, %v", kept, err)
		}
		if whole, err := os.ReadFile(kept[0]); err != nil || !bytes.Equal(whole, raw) {
			t.Fatalf("the copy differs: %v", err)
		}
	}
}

// The disk was full when the first record of a feed arrived.
func TestEmptyFeedDoesNotStopTheStart(t *testing.T) {
	dir, w := t.TempDir(), newWriter(t, 1)
	j, _ := openTestJournal(t, dir)
	fill(t, j, w, 1)
	empty := feedPath(dir, newWriter(t, 2).id)
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, count := openTestJournal(t, dir); count != 1 {
		t.Fatalf("%d records are left", count)
	}
	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Fatalf("the empty file stays: %v", err)
	}
}

func TestNewestRecordsStayAtHand(t *testing.T) {
	j, _ := openTestJournal(t, t.TempDir())
	w := newWriter(t, 1)
	fill(t, j, w, 1000)
	f, size := j.feeds[w.id], 0
	for _, r := range f.recent {
		size += r.size()
	}
	if f.size != size || size > maxRecentBytes || size < maxRecentBytes/2 {
		t.Fatalf("%d records of %d bytes, counted as %d", len(f.recent), size, f.size)
	}
}

func TestJournalRefusesGapsAndForks(t *testing.T) {
	j, _ := openTestJournal(t, t.TempDir())
	w := newWriter(t, 1)
	fill(t, j, w, 2)
	other := *w
	h, r := w.next(kindFault, Fault{ID: "a"})
	h2, r2 := w.next(kindFault, Fault{ID: "b"})
	if err := j.append(h2, r2); !errors.Is(err, errOutOfOrder) {
		t.Fatalf("a gap: %v", err)
	}
	other.prev = sumOf([]byte("another past"))
	hf, rf := other.next(kindFault, Fault{ID: "c"})
	if err := j.append(hf, rf); !errors.Is(err, errForked) {
		t.Fatalf("a fork: %v", err)
	}
	if err := errors.Join(j.append(h, r), j.append(h2, r2)); err != nil {
		t.Fatal(err)
	}
}

func TestManyFeedsKeepFewFilesOpen(t *testing.T) {
	dir := t.TempDir()
	j, _ := openTestJournal(t, dir)
	var writers []*writer
	for k := range 3 * maxOpenFeeds {
		w := newWriter(t, 1)
		w.id.Launch = randomID("l")
		writers = append(writers, w)
		fill(t, j, w, 1+k%3)
	}
	for _, w := range writers {
		fill(t, j, w, 1)
	}
	if len(j.open) > maxOpenFeeds {
		t.Fatalf("%d files are open", len(j.open))
	}
	for _, w := range writers {
		if j.length(w.id) != w.seq {
			t.Fatalf("a feed has %d of %d records", j.length(w.id), w.seq)
		}
	}
}

func TestRecordIsBoundToItsPlaceAndContent(t *testing.T) {
	w := newWriter(t, 1)
	h, r := w.next(kindFault, Fault{ID: "a", Text: "secret"})
	if b, err := r.open(h, w.key); err != nil || b.Kind != kindFault {
		t.Fatalf("%+v, %v", b, err)
	}
	moved := h
	moved.Seq++
	if _, err := r.open(moved, w.key); err == nil {
		t.Fatal("opened at another place")
	}
	changed := r
	changed.Body = slices.Clone(r.Body)
	changed.Body[len(changed.Body)-1] ^= 1
	if _, err := changed.check("c"); err == nil {
		t.Fatal("a changed body passed")
	}
	forged := r
	forged.Head.Raw = slices.Clone(r.Head.Raw)
	forged.Head.Raw[len(forged.Head.Raw)-3] ^= 1
	if _, err := forged.check("c"); err == nil {
		t.Fatal("a changed header passed")
	}
	if _, err := r.check("another contour"); err == nil {
		t.Fatal("accepted in another contour")
	}
	big := make([]byte, maxBodyBytes)
	if _, err := newRecord(w.signer, h, w.key, kindFault, big); err == nil {
		t.Fatal("a record without a limit")
	}
}

// A device ran with a clock years ahead and was then put right. What it says
// after that must not wait until those years have passed.
func TestLastWordOfADeviceDoesNotDependOnItsClock(t *testing.T) {
	before, after := newWriter(t, 1), newWriter(t, 1)
	before.id.Launch, before.start = "l99999999999999999999", 1
	after.id.Launch, after.start = "l00000000000000000000", 2
	type said struct {
		h header
		b body
	}
	var feed []said
	say := func(w *writer, at int64, kind string, data any) {
		h, r := w.next(kind, data)
		b, err := r.open(h, w.key)
		if err != nil {
			t.Fatal(err)
		}
		h.At = at
		feed = append(feed, said{h, b})
	}
	const ahead, now = int64(4e12), int64(1.8e12)
	say(before, ahead, kindPassport, Passport{Name: "old"})
	say(before, ahead, kindAddresses, addresses{[]string{"10.0.0.1:1"}, 1})
	say(before, ahead, kindFault, Fault{ID: "f1", Source: "disk", Text: "full"})
	say(after, now, kindPassport, Passport{Name: "new"})
	say(after, now, kindAddresses, addresses{[]string{"10.0.0.2:1"}, 1})
	say(after, now, kindFault, Fault{ID: "f2", Source: "disk"})
	for _, order := range [][]int{{0, 1, 2, 3, 4, 5}, {3, 4, 5, 0, 1, 2}, {5, 2, 4, 1, 3, 0}} {
		v := newView("x")
		for _, k := range order {
			if err := v.apply(feed[k].h, feed[k].b); err != nil {
				t.Fatal(err)
			}
		}
		id := before.id.Author
		if name, addrs, faults := v.passports[id].value.Name, v.addrs[id].value.List, v.faultsOf(id); name != "new" || !slices.Equal(addrs, []string{"10.0.0.2:1"}) || len(faults) != 0 {
			t.Fatalf("order %v: %s at %v with %v", order, name, addrs, faults)
		}
	}
}

// Records of different feeds arrive in any order; the picture must not depend
// on it.
func TestPictureDoesNotDependOnArrival(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for round := range 150 {
		var feeds [][]body
		var heads [][]header
		ids := []NodeID{}
		writers := []*writer{newWriter(t, 1), newWriter(t, 2), newWriter(t, 3)}
		for _, w := range writers {
			ids = append(ids, w.id.Author)
		}
		// Every author has an own task and two own orders, and speaks of all of them.
		tasks, intents := []string{}, []string{}
		for _, id := range ids {
			tasks = append(tasks, ownedID("t", id, "1"))
			intents = append(intents, ownedID("i", id, "1"), ownedID("i", id, "2"))
		}
		for _, w := range writers {
			var bodies []body
			var hs []header
			gen, rev, prev := uint64(0), uint64(0), genLink("file", 0)
			for range 14 {
				task, intent := tasks[rng.Intn(len(tasks))], intents[rng.Intn(len(intents))]
				nonce := fmt.Sprint(1 + rng.Intn(2))
				var kind string
				var data any
				switch rng.Intn(16) {
				case 0:
					kind, data = kindTask, Task{ID: ownedID("t", w.id.Author, "1"), Nonce: "1", Title: "x"}
				case 1:
					kind, data = kindClaim, claim{Task: task, Epoch: uint64(rng.Intn(4)), Free: rng.Intn(3) == 0, To: ids[rng.Intn(3)]}
				case 2:
					kind, data = kindStep, Step{Task: task, Epoch: uint64(rng.Intn(3)), N: rng.Intn(3), Text: randomID("s")}
				case 3:
					kind, data = kindFinish, Finish{Task: task, Epoch: uint64(rng.Intn(3)), State: TaskDone, At: rng.Int63n(1000)}
				case 4, 5:
					kind, data = kindIntent, Intent{ID: ownedID("i", w.id.Author, nonce), Nonce: nonce, Effect: "e" + nonce, Task: task, Owner: ids[rng.Intn(3)]}
				case 6:
					kind, data = kindStarted, started{intent, "e", "sum"}
				case 7, 8:
					rev++
					prev = prev.next("", intent, StateOK)
					kind, data = kindReceipt, Receipt{Intent: intent, Effect: "e" + nonce, State: []string{StateOK, StateUnknown, StateNews}[rng.Intn(3)], Links: []Link{prev}, N: rng.Intn(3)}
				case 9:
					kind, data = kindApproval, approval{intent, []string{"sum", "another"}[rng.Intn(2)], rng.Intn(3) > 0}
				case 10:
					kind, data = []string{kindRecall, kindVerdict}[rng.Intn(2)], verdict{intent, rng.Intn(2) == 0, doubt{uint64(rng.Intn(2)), rng.Intn(3)}}
				case 11:
					kind, data = kindPassport, Passport{Name: randomID("n")}
				case 12:
					gen, rev = gen+1, 0
					prev = genLink("file", gen)
					kind, data = kindGen, generation{gen}
				case 13:
					rev++
					prev = prev.next("d", "", "outside")
					kind, data = kindObserved, observed{[]Link{prev}, "outside"}
				case 14:
					kind, data = kindFault, Fault{ID: randomID("f"), Source: []string{"disk", "net"}[rng.Intn(2)], Text: []string{"", "full", "slow"}[rng.Intn(3)], At: rng.Int63n(5)}
				case 15:
					kind, data = kindAddresses, addresses{[]string{randomID("a")}, 1}
				}
				h, r := w.next(kind, data)
				b, err := r.open(h, w.key)
				if err != nil {
					t.Fatal(err)
				}
				bodies, hs = append(bodies, b), append(hs, h)
			}
			feeds, heads = append(feeds, bodies), append(heads, hs)
		}
		want := ""
		for order := range 8 {
			v, at := newView(ids[0]), make([]int, len(feeds))
			sealed := -1
			if round%3 == 0 { // some record of an author cannot be read; it arrives at any time
				sealed = rng.Intn(3 * 14)
			}
			for left := 3 * 14; left > 0; left-- {
				if left == sealed {
					v.seal(ids[1])
				}
				k := rng.Intn(len(feeds))
				for at[k] == len(feeds[k]) {
					k = (k + 1) % len(feeds)
				}
				if err := v.apply(heads[k][at[k]], feeds[k][at[k]]); err != nil {
					t.Fatal(err)
				}
				at[k]++
			}
			got := v.String()
			if order == 0 {
				want = got
			} else if got != want {
				t.Fatalf("round %d: the picture depends on the order\n%s\n---\n%s", round, want, got)
			}
			if open := len(v.open); open > len(intents) {
				t.Fatalf("%d open orders", open)
			}
		}
	}
}
