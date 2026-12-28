// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"strings"
	"sync"
)

// Handler receives messages routed to a channel.
type Handler func(Envelope)

// ChannelRouter dispatches envelopes to local subscribers and deduplicates ids.
type ChannelRouter struct {
	mu       sync.RWMutex
	handlers map[string][]Handler
	seen     *seenCache
}

func NewChannelRouter(seenLimit int) *ChannelRouter {
	return &ChannelRouter{
		handlers: make(map[string][]Handler),
		seen:     newSeenCache(seenLimit),
	}
}

func (r *ChannelRouter) Subscribe(channel string, handler Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers[channel] = append(r.handlers[channel], handler)
}

func (r *ChannelRouter) Seen(id string) bool {
	return r.seen.Add(id)
}

// Route delivers an envelope to exact subscribers and prefix wildcard subscribers.
func (r *ChannelRouter) Route(env Envelope) bool {
	if env.ID != "" && r.seen.Add(env.ID) {
		return false
	}

	r.mu.RLock()
	var handlers []Handler
	handlers = append(handlers, r.handlers[env.Channel]...)
	for pattern, subs := range r.handlers {
		if strings.HasSuffix(pattern, "*") && strings.HasPrefix(env.Channel, strings.TrimSuffix(pattern, "*")) {
			handlers = append(handlers, subs...)
		}
	}
	r.mu.RUnlock()

	for _, handler := range handlers {
		handler(env)
	}
	return len(handlers) > 0
}

type seenCache struct {
	mu    sync.Mutex
	limit int
	order []string
	set   map[string]struct{}
}

func newSeenCache(limit int) *seenCache {
	if limit <= 0 {
		limit = 4096
	}
	return &seenCache{limit: limit, set: make(map[string]struct{})}
}

// Add returns true when id was already present.
func (c *seenCache) Add(id string) bool {
	if id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.set[id]; ok {
		return true
	}
	c.set[id] = struct{}{}
	c.order = append(c.order, id)
	for len(c.order) > c.limit {
		old := c.order[0]
		c.order = c.order[1:]
		delete(c.set, old)
	}
	return false
}
