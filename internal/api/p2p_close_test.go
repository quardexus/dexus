// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/quardexus/dexus/internal/p2p"
)

// connectP2PTest connects as node and introduces it.
func connectP2PTest(t *testing.T, httpServer *httptest.Server, node *p2p.Node) *websocket.Conn {
	t.Helper()
	conn := dialP2PTest(t, httpServer)
	hello, err := node.HelloEnvelope("*")
	if err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(context.Background(), conn, hello); err != nil {
		t.Fatal(err)
	}
	return conn
}

func newP2PTestNode(t *testing.T, dir string) *p2p.Node {
	t.Helper()
	node, err := p2p.NewNode(p2p.NodeConfig{DataDir: dir, Name: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	return node
}

func awaitP2PSession(t *testing.T, server *Server, session string) {
	t.Helper()
	node, err := server.ensureP2PNode()
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if peers := node.Peers(); len(peers) == 1 && peers[0].SessionID == session && peers[0].Connected {
			return
		}
	}
	t.Fatalf("session %s is not the connected one: %+v", session, node.Peers())
}

// readP2PTest reports how the next read on conn ends within limit.
func readP2PTest(conn *websocket.Conn, limit time.Duration) <-chan error {
	result := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		var envelope p2p.Envelope
		result <- wsjson.Read(ctx, conn, &envelope)
	}()
	return result
}

func requireClosedByServer(t *testing.T, what string, read <-chan error) {
	t.Helper()
	if err := <-read; websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("%s was not closed by the server: %v", what, err)
	}
}

func TestP2PReconnectClosesTheLastConnection(t *testing.T) {
	server, httpServer := p2pTestServer(t)
	dir := t.TempDir()
	first := newP2PTestNode(t, dir)
	firstRead := readP2PTest(connectP2PTest(t, httpServer, first), 10*time.Second)
	awaitP2PSession(t, server, first.SessionID())
	second := newP2PTestNode(t, dir) // the same node after a restart
	conn := connectP2PTest(t, httpServer, second)
	awaitP2PSession(t, server, second.SessionID())

	requireClosedByServer(t, "the last connection of the node", firstRead)
	awaitP2PSession(t, server, second.SessionID())
	if err := <-readP2PTest(conn, 300*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the new connection did not stay open: %v", err)
	}
}

func TestShutdownClosesP2PConnections(t *testing.T) {
	server, httpServer := p2pTestServer(t)
	node := newP2PTestNode(t, t.TempDir())
	read := readP2PTest(connectP2PTest(t, httpServer, node), 10*time.Second)
	awaitP2PSession(t, server, node.SessionID())
	started := time.Now()
	server.Shutdown()
	if took := time.Since(started); took >= p2pCloseTimeout {
		t.Fatalf("closing a peer that answers took %v", took)
	}
	requireClosedByServer(t, "the peer connection", read)
	requireP2PRefused(t, httpServer)
	server.Shutdown()
}

func requireP2PRefused(t *testing.T, httpServer *httptest.Server) {
	t.Helper()
	for _, path := range []string{"/v1/p2p/status", "/v1/p2p/ws"} {
		response, err := http.Get(httpServer.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s after the shutdown = %d, want 503", path, response.StatusCode)
		}
	}
}

// A peer may never answer the close, for example after a network failure.
func TestShutdownDoesNotWaitForASilentPeer(t *testing.T) {
	t.Parallel()
	server, httpServer := p2pTestServer(t)
	node := newP2PTestNode(t, t.TempDir())
	connectP2PTest(t, httpServer, node) // never reads, so never answers
	awaitP2PSession(t, server, node.SessionID())
	started := time.Now()
	server.Shutdown()
	if took := time.Since(started); took > p2pCloseTimeout+2*time.Second {
		t.Fatalf("the shutdown took %v", took)
	}
}

func TestShutdownWithoutP2PDoesNotStartIt(t *testing.T) {
	server, httpServer := p2pTestServer(t)
	server.Shutdown()
	requireP2PRefused(t, httpServer)
}
