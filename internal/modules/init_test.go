// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/quardexus/dexus/internal/config"
)

// A module may need minutes to open its port. Its parameters wait for it, and a
// program that listens on ::1 under the same number never gets them.
func TestParametersWaitForThePortOfTheModule(t *testing.T) {
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := first.Addr().(*net.TCPAddr).Port
	serve := func(listener net.Listener) <-chan string {
		got := make(chan string, 10)
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			got <- r.Method + " " + r.URL.Path + " " + r.Header.Get(initTokenHeader) + " " + string(body)
		})}
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() { _ = server.Close() })
		return got
	}
	var foreign <-chan string
	if other, err := net.Listen("tcp", net.JoinHostPort("::1", strconv.Itoa(port))); err == nil {
		foreign = serve(other)
	}
	_ = first.Close()

	pause := initPause
	initPause = time.Millisecond
	t.Cleanup(func() { initPause = pause })
	m := NewManager(&config.Config{})
	instance := &ModuleInstance{Name: "slow", Port: port, InitToken: "token-of-this-start", Parameters: map[string]any{"password": "secret"}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ended := make(chan struct{})
	go func() { defer close(ended); m.initModule(ctx, instance) }()
	select {
	case <-ended:
		t.Fatal("gave up before the module listened")
	case <-time.After(500 * time.Millisecond): // hundreds of attempts, but for Windows, where each takes long
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	got := serve(listener)
	select {
	case request := <-got:
		if request != `POST /_dexus/init token-of-this-start {"password":"secret"}` {
			t.Fatalf("the module got %q", request)
		}
	case <-ctx.Done():
		t.Fatal("the module never got its parameters")
	}
	<-ended
	select {
	case request := <-foreign:
		t.Fatalf("another program got %q", request)
	default:
	}
}
