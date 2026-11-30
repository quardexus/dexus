// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package p2p

import (
	"encoding/json"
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
