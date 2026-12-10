// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus
package dockerclient

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestContainerStopAllowsMaximumGraceAndWaitsForDaemonCleanup(t *testing.T) {
	c, daemon, spec, root := moduleFixture(t)
	spec.GraceMS = 60000
	handle, err := c.StartModule(context.Background(), spec, "demo", root, filepath.Join(root, "journal"), 34100, "init-token")
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	c.run = func(ctx context.Context, exe string, args []string) (Result, error) {
		if len(args) > 5 && args[2] == "container" && args[3] == "stop" {
			if args[4] != "--time" || args[5] != "60" {
				t.Errorf("configured grace was lost: %v", args)
			}
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) <= 60*time.Second || time.Until(deadline) > ModuleCleanupTimeout {
				t.Errorf("cleanup budget does not cover configured grace: %v", deadline)
			}
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return Result{}, ctx.Err()
			}
		}
		return daemon.run(ctx, exe, args)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- handle.Stop(context.Background()) }()
	<-entered
	select {
	case err := <-stopped:
		t.Fatalf("stop returned before daemon cleanup: %v", err)
	default:
	}
	unblock()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if daemon.state != nil || daemon.volume == "" {
		t.Fatal("cleanup failed or retained data was deleted")
	}
}

func TestContainerStopAndStatusCancellationIncludesOperationLock(t *testing.T) {
	handle := &ModuleHandle{}
	if err := handle.mu.Lock(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer handle.mu.Unlock()
	for _, kind := range []string{"stop", "state", "logs"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				var err error
				switch kind {
				case "stop":
					err = handle.Stop(ctx)
				case "state":
					_, err = handle.State(ctx)
				case "logs":
					_, err = handle.Logs(ctx)
				}
				result <- err
			}()
			select {
			case err := <-result:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("queued %s = %v", kind, err)
				}
			case <-time.After(time.Second):
				t.Fatalf("queued %s ignored caller deadline", kind)
			}
		})
	}
}
