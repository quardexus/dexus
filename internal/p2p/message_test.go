// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewEnvelopeDefaults(t *testing.T) {
	env, err := NewEnvelope("node_a", "", ChannelModuleEvent, TypePing, map[string]string{"ok": "true"})
	require.NoError(t, err)
	require.Equal(t, ProtocolVersion, env.Version)
	require.NotEmpty(t, env.ID)
	require.Equal(t, BroadcastTarget, env.To)
	require.Equal(t, DefaultTTL, env.TTL)
	require.NotZero(t, env.Timestamp)

	var payload map[string]string
	require.NoError(t, env.DecodePayload(&payload))
	require.Equal(t, "true", payload["ok"])
}

func TestHelloPayloadShape(t *testing.T) {
	payload := HelloPayload{
		Type:            TypeHello,
		Protocol:        ProtocolName,
		ProtocolVersion: ProtocolVersion,
		NodeID:          "node_a",
		SessionID:       "sess_a",
	}
	data, err := json.Marshal(payload)
	require.NoError(t, err)
	require.Contains(t, string(data), `"session_id":"sess_a"`)
}
