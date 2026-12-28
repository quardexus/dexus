// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func quickWatch(t *testing.T, times watchTimes) {
	t.Helper()
	before := watching
	watching = times
	t.Cleanup(func() { watching = before })
}

// An idle container costs one waiting process and one question a minute, not
// ten processes a second.
func TestWaitingForAContainerIsCheap(t *testing.T) {
	quickWatch(t, watchTimes{look: 200 * time.Millisecond, again: time.Millisecond, silence: time.Minute})
	c, f, s, root := moduleFixture(t)
	h := startDemo(t, c, s, root)
	var mu sync.Mutex
	var calls []string
	c.run = func(ctx context.Context, exe string, args []string) (Result, error) {
		mu.Lock()
		calls = append(calls, strings.Join(args[2:min(4, len(args))], " "))
		third := len(calls) == 5
		mu.Unlock()
		if args[3] == "wait" {
			if third {
				f.state.State.Running = false
				return Result{Stdout: []byte("0")}, nil
			}
			<-ctx.Done()
			return Result{}, ctx.Err()
		}
		return f.run(ctx, exe, args)
	}
	if err := h.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"container wait", "container inspect", "container wait", "container inspect", "container wait", "container inspect"}
	if !slices.Equal(calls, want) {
		t.Fatalf("two quiet rounds and the end asked Docker %v", calls)
	}
}

// A sleep of the computer or a paused Docker Desktop is no end of the app.
func TestSilentDockerDoesNotEndAContainer(t *testing.T) {
	for _, tc := range []struct {
		name          string
		silent, limit time.Duration
		ends          bool
	}{
		{"short", 150 * time.Millisecond, time.Minute, true},
		{"for good", time.Hour, 100 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quickWatch(t, watchTimes{look: time.Minute, again: 5 * time.Millisecond, silence: tc.limit})
			c, f, s, root := moduleFixture(t)
			h := startDemo(t, c, s, root)
			back := time.Now().Add(tc.silent)
			c.run = func(ctx context.Context, exe string, args []string) (Result, error) {
				if time.Now().Before(back) {
					return Result{}, errors.New("the pipe is not there")
				}
				if len(args) > 3 && args[3] == "wait" {
					f.state = nil
					return Result{}, nil
				}
				return f.run(ctx, exe, args)
			}
			begun := time.Now()
			err := h.Wait(context.Background())
			if tc.ends != (err == nil) {
				t.Fatalf("waiting ended with %v", err)
			}
			if tc.ends && time.Since(begun) < tc.silent {
				t.Fatal("the silence was taken for the end of the container")
			}
		})
	}
	t.Run("stopped meanwhile", func(t *testing.T) {
		c, _, s, root := moduleFixture(t)
		h := startDemo(t, c, s, root)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := h.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

// Every line comes once, also when the stream was cut and begins again, and the
// messages of the Docker CLI are not the app's.
func TestContainerLogComesOnceAndWhole(t *testing.T) {
	quickWatch(t, watchTimes{again: time.Millisecond})
	c, _, s, root := moduleFixture(t)
	h := startDemo(t, c, s, root)
	at := func(second int, text string) string { return fmt.Sprintf("2026-11-22T00:00:%02d.5Z %s", second, text) }
	long := at(4, strings.Repeat("x", maxLogLine*2))
	streams := [][]string{
		{at(1, "one") + "\r\n" + at(2, "tw"), "o\n" + at(2, "two again\n"), "Error response from daemon: gone\n"},
		{at(2, "two\n"), at(2, "two again\n"), at(3, "three\n"), long[:maxLogLine], long[maxLogLine:] + "\n" + at(5, "five\n")},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var asked [][]string
	c.stream = func(_ context.Context, _ string, args []string, w io.Writer) error {
		asked = append(asked, args[2:])
		if len(asked) > len(streams) {
			cancel()
			if !slices.Contains(args, "--follow") {
				_, _ = io.WriteString(w, at(5, "five\n")+at(6, "last words"))
			}
			return nil
		}
		for _, piece := range streams[len(asked)-1] {
			if n, err := io.WriteString(w, piece); n != len(piece) || err != nil {
				t.Errorf("wrote %d of %d: %v", n, len(piece), err)
			}
		}
		return errors.New("the stream was cut")
	}
	var got strings.Builder
	log := h.Log(&got)
	log.Follow(ctx)
	log.Rest(context.Background())
	lines := strings.Split(strings.TrimSuffix(got.String(), "\n"), "\n")
	want := []string{at(1, "one"), at(2, "two"), at(2, "two again"), at(3, "three"), long[:maxLogLine], at(5, "five"), at(6, "last words")}
	if !slices.Equal(lines, want) {
		for i := range lines {
			lines[i] = lines[i][:min(len(lines[i]), 60)]
		}
		t.Fatalf("got %d lines: %q", len(lines), lines)
	}
	if slices.Contains(asked[0], "--since") || !slices.Contains(asked[1], "2026-11-22T00:00:02.5Z") || !slices.Contains(asked[1], "--follow") || slices.Contains(asked[len(asked)-1], "--follow") {
		t.Fatalf("asked %v", asked)
	}
}
