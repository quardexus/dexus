// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// slowConn takes as long to close as a peer that does not answer.
type slowConn struct {
	stubP2PConn
	closing, answer chan struct{}
}

func newSlowConn() slowConn {
	return slowConn{closing: make(chan struct{}), answer: make(chan struct{})}
}

func (c slowConn) Close() error {
	close(c.closing)
	<-c.answer
	return nil
}

func requireSoon(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal(what)
	}
}

func finished(f func()) <-chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	return done
}

func TestNewConnectionOfANodeClosesItsLastOne(t *testing.T) {
	node, err := NewNode(NodeConfig{DataDir: t.TempDir()})
	require.NoError(t, err)
	first, second := newSlowConn(), newSlowConn()
	defer close(first.answer)
	defer close(second.answer)
	old := NewPeer(PeerInfo{NodeID: "remote", SessionID: "one"}, first)
	node.AddPeer(old)
	node.AddPeer(old) // the same peer again is not a new connection
	requireSoon(t, "adding a peer waited for the last connection to close", finished(func() {
		node.AddPeer(NewPeer(PeerInfo{NodeID: "remote", SessionID: "two"}, second))
	}))
	requireSoon(t, "the replaced connection stayed open", first.closing)

	var peers []PeerInfo
	requireSoon(t, "listing peers waited for the last connection to close", finished(func() { peers = node.Peers() }))
	require.Len(t, peers, 1)
	require.Equal(t, "two", peers[0].SessionID)
	require.True(t, peers[0].Connected)
	select {
	case <-second.closing:
		t.Fatal("the new connection was closed")
	default:
	}
}

func TestClosedNodeKeepsNoConnection(t *testing.T) {
	node, err := NewNode(NodeConfig{DataDir: t.TempDir()})
	require.NoError(t, err)
	first, second, late := newSlowConn(), newSlowConn(), newSlowConn()
	node.AddPeer(NewPeer(PeerInfo{NodeID: "a"}, first))
	node.AddPeer(NewPeer(PeerInfo{NodeID: "b"}, second))
	node.AddPeer(NewPeer(PeerInfo{NodeID: "known only"}, nil))
	closed := finished(node.Close)
	requireSoon(t, "a connection stayed open", first.closing)
	requireSoon(t, "connections are closed one after another", second.closing)
	requireSoon(t, "listing peers waited for the connections to close", finished(func() {
		for _, peer := range node.Peers() {
			require.False(t, peer.Connected)
		}
	}))
	node.AddPeer(NewPeer(PeerInfo{NodeID: "c"}, late))
	requireSoon(t, "the closed node accepted a connection", late.closing)
	require.Len(t, node.Peers(), 3)
	select {
	case <-closed:
		t.Fatal("close returned before its connections were closed")
	default:
	}
	close(first.answer)
	close(second.answer)
	close(late.answer)
	requireSoon(t, "close did not return", closed)
	node.Broadcast(context.Background(), Envelope{Channel: ChannelControl})
	node.Close()
}
