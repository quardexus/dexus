// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/quardexus/dexus/internal/config"
	"github.com/quardexus/dexus/internal/p2p"
)

func p2pTestServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	server := NewServer(&config.Config{Server: config.ServerConfig{
		Host: "127.0.0.1", Port: 33787, P2PDataDir: t.TempDir(),
	}})
	httpServer := httptest.NewServer(server)
	t.Cleanup(httpServer.Close)
	return server, httpServer
}

func dialP2PTest(t *testing.T, httpServer *httptest.Server) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/v1/p2p/ws"
	conn, _, err := websocket.Dial(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	var serverHello p2p.Envelope
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := wsjson.Read(ctx, conn, &serverHello); err != nil {
		t.Fatalf("read server hello: %v", err)
	}
	if err := p2p.VerifyEnvelope(serverHello, time.Now()); err != nil {
		t.Fatalf("server hello signature: %v", err)
	}
	return conn
}

func TestP2PWebSocketRejectsUnsignedFirstHello(t *testing.T) {
	server, httpServer := p2pTestServer(t)
	conn := dialP2PTest(t, httpServer)
	unsigned, err := p2p.NewEnvelope("claimed-node", "*", p2p.ChannelControl, p2p.TypeHello, p2p.HelloPayload{
		Type: p2p.TypeHello, Protocol: p2p.ProtocolName,
		ProtocolVersion: p2p.ProtocolVersion, NodeID: "claimed-node",
		SessionID: "session", PublicKey: "forged",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(context.Background(), conn, unsigned); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var ignored p2p.Envelope
	if err := wsjson.Read(ctx, conn, &ignored); err == nil {
		t.Fatal("unsigned hello connection remained open")
	}
	node, err := server.ensureP2PNode()
	if err != nil {
		t.Fatal(err)
	}
	if len(node.Peers()) != 0 {
		t.Fatalf("unsigned peer was registered: %#v", node.Peers())
	}
}

func TestP2PWebSocketBindsPeerToSignedHello(t *testing.T) {
	server, httpServer := p2pTestServer(t)
	conn := dialP2PTest(t, httpServer)
	peerNode, err := p2p.NewNode(p2p.NodeConfig{DataDir: t.TempDir(), Name: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	hello, err := peerNode.HelloEnvelope("*")
	if err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(context.Background(), conn, hello); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		node, nodeErr := server.ensureP2PNode()
		if nodeErr != nil {
			t.Fatal(nodeErr)
		}
		peers := node.Peers()
		if len(peers) == 1 {
			if peers[0].NodeID != peerNode.ID() {
				t.Fatalf("peer = %#v", peers[0])
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("signed peer was not registered")
}

func TestP2PWebSocketDisconnectClosesPeerState(t *testing.T) {
	server, httpServer := p2pTestServer(t)
	conn := dialP2PTest(t, httpServer)
	peerNode, err := p2p.NewNode(p2p.NodeConfig{DataDir: t.TempDir(), Name: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	hello, err := peerNode.HelloEnvelope("*")
	if err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(context.Background(), conn, hello); err != nil {
		t.Fatal(err)
	}

	node, err := server.ensureP2PNode()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	connected := false
	for time.Now().Before(deadline) {
		peers := node.Peers()
		if len(peers) == 1 && peers[0].Connected {
			connected = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !connected {
		t.Fatal("signed peer did not become connected")
	}

	_ = conn.Close(websocket.StatusNormalClosure, "bye")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		peers := node.Peers()
		if len(peers) == 1 && !peers[0].Connected {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("peer stayed marked connected after websocket disconnect: %#v", node.Peers())
}
