// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// An answer that is ready while the link is down for a moment, too short to
// count as a loss of the device, still arrives.
func TestAnswerLostInAShortBreakIsAskedForAgain(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.host.infer = func(context.Context, json.RawMessage, func(string)) (json.RawMessage, error) {
			time.Sleep(5 * time.Second)
			return json.RawMessage(`"answer"`), nil
		}
		b.host.slow = 5 * time.Second
		b.host.disk["file"] = []string{"line"}
		type result struct {
			raw json.RawMessage
			err error
		}
		got := make(chan result, 2)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		go func() {
			raw, err := a.Infer(ctx, f.contour, b.ID(), json.RawMessage(`{"q":1}`), nil)
			got <- result{raw, err}
		}()
		go func() {
			raw, err := a.Read(ctx, f.contour, Action{Node: b.ID(), Call: callOf("get", "file", "")})
			got <- result{raw, err}
		}()
		time.Sleep(4 * time.Second)
		f.net.set("a", "b", false)
		time.Sleep(3 * time.Second)
		f.net.set("a", "b", true)
		for range 2 {
			if r := <-got; r.err != nil || !strings.Contains(string(r.raw), "answer") && !strings.Contains(string(r.raw), "line") {
				t.Errorf("%s %v", r.raw, r.err)
			}
		}
		if b.host.asked != 1 {
			t.Errorf("the model answered %d times", b.host.asked)
		}
	})
}

// A long answer of the model does not make its request travel again and again.
func TestLongWorkIsNotOrderedAgain(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.host.slow = 10 * time.Minute
		if _, err := a.Read(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("get", "file", "")}); err != nil {
			t.Fatal(err)
		}
		if n := len(b.host.ran); n != 1 {
			t.Fatalf("the read ran %d times", n)
		}
	})
}

func TestAnswerThatIsTooLongIsAnError(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		long, _ := json.Marshal(string(bytes.Repeat([]byte("x"), 17<<20)))
		b.host.override(func(Call) *Outcome { return &Outcome{Result: long} })
		_, err := a.Read(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("get", "file", "")})
		if err == nil || !strings.Contains(err.Error(), "too long") || !a.direct(b) {
			t.Fatalf("%v, linked %v", err, a.direct(b))
		}
	})
}

// Clocks that differ much are named as the reason; nobody waits for nothing.
func TestClocksThatDifferAreTheReason(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		c, _ := a.Node.contour(f.contour)
		heard := make(chan packetIn, 1)
		a.Node.mu.Lock()
		a.Node.calls["r-old"+string(b.ID())] = &calling{done: heard, parts: make(chan []byte), lost: make(chan struct{}, 1)}
		a.Node.mu.Unlock()
		body, _ := json.Marshal(readRequest{Call: callOf("get", "file", "")})
		a.postAt(c, packetHead{ID: "r-old", To: b.ID(), Kind: "read"}, body, time.Now().Add(-time.Hour))
		select {
		case in := <-heard:
			if !in.head.Failed || !strings.Contains(string(in.body), "clocks") {
				t.Fatalf("%+v %s", in.head, in.body)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no answer")
		}
		if len(b.host.ran) != 0 {
			t.Fatal("an old request was carried out")
		}
	})
}

// postAt sends a packet of a device whose clock shows another time.
func (d *device) postAt(c *contour, h packetHead, plain []byte, at time.Time) {
	d.t.Helper()
	c.mu.Lock()
	member := c.m.Active[h.To]
	c.mu.Unlock()
	h.Contour, h.From, h.At = c.id, d.ID(), at.UnixMilli()
	sealed, err := sealTo(member.Box, plain, h.context())
	if err != nil {
		d.t.Fatal(err)
	}
	h.Sum = sumOf(sealed)
	raw, _ := json.Marshal(h)
	doc, err := signRaw(d.o.Signer, packetContext, raw)
	if err != nil {
		d.t.Fatal(err)
	}
	d.Node.route(c.id, h.To).send(message{T: "rpc", Contour: c.id, Packet: &packet{Doc: doc}, payload: sealed})
}

// slowBlob gives one piece later than the pieces after it.
type slowBlob struct {
	*bytes.Reader
	wait func(off int64)
}

func (slowBlob) Close() error { return nil }

func (b slowBlob) ReadAt(p []byte, off int64) (int, error) {
	b.wait(off)
	return b.Reader.ReadAt(p, off)
}

type blobHost struct {
	*testHost
	blob func(string) (Blob, error)
}

func (h *blobHost) Blob(_ context.Context, _ Caller, name string) (Blob, error) { return h.blob(name) }

// A copy that broke off goes on from where it is whole, not from the last
// piece that arrived.
func TestBrokenCopyHasNoHole(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		want := make([]byte, 3<<20)
		for k := range want {
			want[k] = byte(k%251 + 1)
		}
		var fast atomic.Bool
		a := f.device("a")
		b := f.device("b", func(o *Options) {
			o.Host = &blobHost{testHost: o.Host.(*testHost), blob: func(string) (Blob, error) {
				return slowBlob{bytes.NewReader(want), func(off int64) {
					if !fast.Load() && off == 2*blobChunk {
						time.Sleep(5 * time.Second)
					}
				}}, nil
			}}
		})
		f.join(a, b)
		file := &memFile{}
		go func() {
			time.Sleep(3 * time.Second)
			f.net.set("a", "b", false)
			time.Sleep(30 * time.Second)
			fast.Store(true)
			f.net.set("a", "b", true)
		}()
		got, err := a.Fetch(context.Background(), f.contour, b.ID(), "x", file, 0, 1<<30)
		if err == nil || got != 2*blobChunk || !bytes.Equal(file.data[:got], want[:got]) {
			t.Fatalf("broke off at %d: %v", got, err)
		}
		time.Sleep(time.Minute)
		size, err := a.Fetch(context.Background(), f.contour, b.ID(), "x", file, got, 1<<30)
		if err != nil || size != int64(len(want)) || !bytes.Equal(file.data, want) {
			t.Fatalf("resumed: %d bytes, %v", size, err)
		}
	})
}

type endless struct{}

func (endless) ReadAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (endless) Size() int64                           { return 1 << 50 }
func (endless) Close() error                          { return nil }

// The one who copies decides how much it takes.
func TestCopyHasALimit(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a := f.device("a")
		b := f.device("b", func(o *Options) {
			o.Host = &blobHost{testHost: o.Host.(*testHost), blob: func(string) (Blob, error) { return endless{}, nil }}
		})
		f.join(a, b)
		out := &memFile{}
		if _, err := a.Fetch(context.Background(), f.contour, b.ID(), "x", out, 0, 1<<20); err == nil || len(out.data) != 0 {
			t.Fatalf("%d bytes are written: %v", len(out.data), err)
		}
	})
}

type lying struct{ size int64 }

func (lying) ReadAt(p []byte, _ int64) (int, error) { return len(p), nil }
func (b lying) Size() int64                         { return b.size }
func (lying) Close() error                          { return nil }

// The size is what the other side says; nothing beyond it is written.
func TestCopyIsNotLongerThanItsSize(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a := f.device("a")
		var size atomic.Int64
		b := f.device("b", func(o *Options) {
			o.Host = &blobHost{testHost: o.Host.(*testHost), blob: func(string) (Blob, error) { return lying{size.Load()}, nil }}
		})
		f.join(a, b)
		for _, said := range []int64{10, 0, -1} {
			size.Store(said)
			out := &memFile{}
			if _, err := a.Fetch(context.Background(), f.contour, b.ID(), "x", out, 0, 1<<20); err == nil || len(out.data) != 0 {
				t.Errorf("said %d: %d bytes are written: %v", said, len(out.data), err)
			}
		}
		size.Store(10)
		if _, err := a.Fetch(context.Background(), f.contour, b.ID(), "x", &memFile{}, 20, 1<<20); err == nil {
			t.Error("content that has become shorter is taken for whole")
		}
	})
}

// The connection breaks for a moment while a model writes. The text goes on when
// it is back, not only at the end.
func TestTextGoesOnAfterAShortBreak(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.host.infer = func(_ context.Context, _ json.RawMessage, emit func(string)) (json.RawMessage, error) {
			for range 100 {
				emit("x")
				time.Sleep(time.Second)
			}
			return json.RawMessage(`"answer"`), nil
		}
		var text atomic.Int64
		done := make(chan error, 1)
		go func() {
			_, err := a.Infer(context.Background(), f.contour, b.ID(), json.RawMessage(`{}`), func(s string) { text.Add(int64(len(s))) })
			done <- err
		}()
		time.Sleep(20 * time.Second)
		f.net.set("a", "b", false)
		time.Sleep(3 * time.Second)
		f.net.set("a", "b", true)
		time.Sleep(20 * time.Second)
		if n := text.Load(); n < 38 || n > 45 {
			t.Fatalf("%d of 43 pieces are shown", n)
		}
		if err := <-done; err != nil || text.Load() != 100 || b.host.asked != 1 {
			t.Fatalf("%d pieces, the model was asked %d times: %v", text.Load(), b.host.asked, err)
		}
	})
}

// One member does not take all places for live requests.
func TestRequestsOfAMemberAreLimited(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b, c := f.device("a"), f.device("b"), f.device("c")
		f.join(b, a, c)
		var held atomic.Bool
		held.Store(true)
		b.host.override(func(Call) *Outcome {
			for held.Load() {
				time.Sleep(time.Second)
			}
			return &Outcome{Result: json.RawMessage(`1`)}
		})
		read := func(by *device, result chan<- error) {
			_, err := by.Read(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("get", "file", "")})
			result <- err
		}
		many, one := make(chan error, 3*maxServingOne), make(chan error, 1)
		for range 3 * maxServingOne {
			go read(a, many)
		}
		time.Sleep(time.Second)
		if len(many) != 2*maxServingOne {
			t.Fatalf("%d requests of one device are refused", len(many))
		}
		go read(c, one)
		time.Sleep(time.Second)
		held.Store(false)
		if err := <-one; err != nil {
			t.Fatalf("another device gets no answer: %v", err)
		}
	})
}

// The overview is sent at every change, so it holds what is shown.
func TestOverviewStaysSmall(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a := f.device("a")
		f.join(a)
		a.host.think = false
		long := strings.Repeat("é", 20<<10)
		open, err := a.Give(f.contour, Task{Title: "open", Text: long})
		if err != nil {
			t.Fatal(err)
		}
		last := ""
		for k := range recentLimit + 20 {
			time.Sleep(time.Second)
			task, err := a.Give(f.contour, Task{Title: fmt.Sprint(k), Text: long})
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Cancel(f.contour, task.ID, long); err != nil {
				t.Fatal(err)
			}
			last = task.ID
		}
		o, err := a.Overview(f.contour)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(o)
		if len(o.Tasks) != recentLimit+1 || o.Tasks[0].ID != last || o.Tasks[recentLimit].ID != open.ID || len(raw) > 200<<10 {
			t.Fatalf("%d tasks, %d bytes", len(o.Tasks), len(raw))
		}
		if d := f.taskState(a, last); d.Text != long || d.Result != long {
			t.Fatal("the whole text is lost")
		}
	})
}
