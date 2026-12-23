// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bytes"
	"context"
	"encoding/json"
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
