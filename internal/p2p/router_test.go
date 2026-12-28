// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRouterDeduplicatesMessages(t *testing.T) {
	router := NewChannelRouter(8)
	count := 0
	router.Subscribe(ChannelControl, func(Envelope) { count++ })

	env := Envelope{ID: "msg_1", Channel: ChannelControl}
	require.True(t, router.Route(env))
	require.False(t, router.Route(env))
	require.Equal(t, 1, count)
}

func TestRouterWildcardSubscription(t *testing.T) {
	router := NewChannelRouter(8)
	var got string
	router.Subscribe("app.*", func(env Envelope) { got = env.Channel })

	require.True(t, router.Route(Envelope{ID: "msg_1", Channel: "app.chat"}))
	require.Equal(t, "app.chat", got)
}
