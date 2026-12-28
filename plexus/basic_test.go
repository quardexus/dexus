// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestJoinOrderAndRead(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		f.agree()
		wantState(t, f.order(a, b, callOf("add", "file", "x")), StateOK)
		wantState(t, f.order(b, a, callOf("add", "file", "y")), StateOK)
		if got := b.host.list("file"); !slices.Equal(got, []string{"x"}) {
			t.Fatalf("b has %v", got)
		}
		raw, err := a.Read(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("get", "file", "")})
		if err != nil || string(raw) != `["x"]` {
			t.Fatalf("read %s, %v", raw, err)
		}
		if _, err := a.Read(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("add", "file", "z")}); err == nil {
			t.Fatal("a change passed as a read")
		}
		f.agree()
	})
}

func TestOrderWaitsForAnOfflineDevice(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		f.join(a, b)
		b.stop()
		i := f.order(a, b, callOf("add", "file", "later"))
		wantState(t, i, StateOpen)
		if _, err := a.Read(context.Background(), f.contour, Action{Node: b.ID(), Call: callOf("get", "file", "")}); !errors.Is(err, ErrOffline) && !errors.Is(err, ErrGone) {
			t.Fatalf("a read of a dead device: %v", err)
		}
		b.start()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		i, err := a.Answer(ctx, f.contour, i.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		wantState(t, i, StateOK)
		if got := b.host.list("file"); !slices.Equal(got, []string{"later"}) {
			t.Fatalf("b has %v", got)
		}
	})
}
