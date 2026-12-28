// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNodeIDPersists(t *testing.T) {
	dir := t.TempDir()
	a, err := NewNode(NodeConfig{DataDir: dir})
	require.NoError(t, err)
	b, err := NewNode(NodeConfig{DataDir: dir})
	require.NoError(t, err)

	require.Equal(t, a.ID(), b.ID())
	require.NotEqual(t, a.SessionID(), b.SessionID())
}

func TestNodeHelloEnvelope(t *testing.T) {
	node, err := NewNode(NodeConfig{
		DataDir:      t.TempDir(),
		Name:         "home-pc",
		DexusVersion: "0.2.0",
		ListenURLs:   []string{"http://127.0.0.1:33787"},
		Channels:     []string{ChannelControl, ChannelModuleEvent},
		Features:     []string{"blob_pull"},
	})
	require.NoError(t, err)

	env, err := node.HelloEnvelope("")
	require.NoError(t, err)
	require.Equal(t, TypeHello, env.Type)
	require.Equal(t, ChannelControl, env.Channel)

	var hello HelloPayload
	require.NoError(t, env.DecodePayload(&hello))
	require.Equal(t, ProtocolName, hello.Protocol)
	require.Equal(t, node.ID(), hello.NodeID)
	require.Equal(t, node.SessionID(), hello.SessionID)
	require.Contains(t, hello.Features, "blob_pull")
	require.Equal(t, env.Pubkey, hello.PublicKey)
	require.NoError(t, VerifyEnvelope(*env, time.Now()))
}

func TestSignedEnvelopeRejectsTampering(t *testing.T) {
	node, err := NewNode(NodeConfig{DataDir: t.TempDir()})
	require.NoError(t, err)
	env, err := node.HelloEnvelope("")
	require.NoError(t, err)

	tampered := *env
	tampered.Payload, _ = json.Marshal(map[string]interface{}{"node_id": "attacker"})
	require.Error(t, VerifyEnvelope(tampered, time.Now()))

	wrongSender := *env
	wrongSender.From = "someone-else"
	require.Error(t, VerifyEnvelope(wrongSender, time.Now()))

	unsigned, err := NewEnvelope("node_a", "*", ChannelControl, TypePing, PingPayload{At: time.Now()})
	require.NoError(t, err)
	require.False(t, node.HandleEnvelope(*unsigned))
}

type stubP2PConn struct{ remoteAddr string }

func (c stubP2PConn) Send(context.Context, Envelope) error      { return nil }
func (c stubP2PConn) Receive(context.Context) (Envelope, error) { return Envelope{}, nil }
func (c stubP2PConn) Close() error                              { return nil }
func (c stubP2PConn) RemoteAddr() string                        { return c.remoteAddr }
func (c stubP2PConn) Transport() string                         { return "websocket" }

func TestHandleControlRejectsForgedHelloAndPreservesActiveConn(t *testing.T) {
	local, err := NewNode(NodeConfig{DataDir: t.TempDir(), Name: "local"})
	require.NoError(t, err)
	remote, err := NewNode(NodeConfig{DataDir: t.TempDir(), Name: "remote-v1", Features: []string{"blob_pull"}})
	require.NoError(t, err)
	impostor, err := NewNode(NodeConfig{DataDir: t.TempDir(), Name: "impostor"})
	require.NoError(t, err)

	// Unsigned or forged-sender TypeHello routed directly to handleControl must be ignored.
	unsignedHello, err := NewEnvelope("fake-node", "*", ChannelControl, TypeHello, HelloPayload{
		Type: TypeHello, Protocol: ProtocolName, ProtocolVersion: ProtocolVersion,
		NodeID: "fake-node", SessionID: "s1", PublicKey: "bad",
	})
	require.NoError(t, err)
	local.handleControl(*unsignedHello)
	require.Empty(t, local.Peers())

	mismatched, err := NewEnvelope(impostor.ID(), "*", ChannelControl, TypeHello, remote.HelloPayload())
	require.NoError(t, err)
	require.NoError(t, impostor.SignEnvelope(mismatched))
	local.handleControl(*mismatched)
	require.Empty(t, local.Peers())

	// Register an active WebSocket-backed peer, then handle an updated control TypeHello.
	active := NewPeer(PeerInfo{NodeID: remote.ID(), SessionID: remote.SessionID(), Name: "remote-v1"}, stubP2PConn{remoteAddr: "127.0.0.1:4567"})
	local.AddPeer(active)

	remote.cfg.Name = "remote-v2"
	remote.cfg.Features = []string{"blob_pull", "sync"}
	updatedHello, err := remote.HelloEnvelope("*")
	require.NoError(t, err)
	local.handleControl(*updatedHello)

	peers := local.Peers()
	require.Len(t, peers, 1)
	require.True(t, peers[0].Connected)
	require.Equal(t, "remote-v2", peers[0].Name)
	require.Equal(t, []string{"blob_pull", "sync"}, peers[0].Features)
	require.Equal(t, "127.0.0.1:4567", peers[0].RemoteAddr)
	require.NotNil(t, active.Conn())
}

// Any key is let in, so a node remembers only who is connected, and not everybody.
func TestPeersAreForgottenAndLimited(t *testing.T) {
	node, err := NewNode(NodeConfig{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	peer := func(id int) *Peer { return NewPeer(PeerInfo{NodeID: fmt.Sprint(id)}, nil) }
	var first *Peer
	for id := range maxPeers {
		p := peer(id)
		if !node.AddPeer(p) {
			t.Fatalf("peer %d is refused", id)
		}
		if id == 0 {
			first = p
		}
	}
	if node.AddPeer(peer(maxPeers)) || len(node.Peers()) != maxPeers {
		t.Fatalf("%d peers", len(node.Peers()))
	}
	again := peer(0) // a known one may always come back
	if !node.AddPeer(again) {
		t.Fatal("a reconnection is refused")
	}
	node.RemovePeer(first) // the end of its former connection
	if len(node.Peers()) != maxPeers {
		t.Fatal("the new connection is forgotten together with the former one")
	}
	node.RemovePeer(again)
	if !node.AddPeer(peer(maxPeers)) {
		t.Fatal("a free place is not used")
	}
}
