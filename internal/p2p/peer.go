// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"sync"
	"time"
)

// PeerInfo is the serializable view of a known p2p node.
type PeerInfo struct {
	NodeID     string    `json:"node_id"`
	SessionID  string    `json:"session_id,omitempty"`
	Name       string    `json:"name,omitempty"`
	ListenURLs []string  `json:"listen_urls,omitempty"`
	Channels   []string  `json:"channels,omitempty"`
	Features   []string  `json:"features,omitempty"`
	LastSeen   time.Time `json:"last_seen,omitempty"`
	Connected  bool      `json:"connected"`
	Transport  string    `json:"transport,omitempty"`
	RemoteAddr string    `json:"remote_addr,omitempty"`
}

// Peer tracks one active or recently known remote node.
type Peer struct {
	mu sync.RWMutex

	info PeerInfo
	conn Conn
}

func NewPeer(info PeerInfo, conn Conn) *Peer {
	info.LastSeen = time.Now().UTC()
	info.Connected = conn != nil
	if conn != nil {
		info.Transport = conn.Transport()
		info.RemoteAddr = conn.RemoteAddr()
	}
	return &Peer{info: info, conn: conn}
}

func (p *Peer) Info() PeerInfo {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.info
}

func (p *Peer) Touch() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.info.LastSeen = time.Now().UTC()
}

// UpdateControlInfo refreshes signed control metadata without dropping an
// active connection held by this peer.
func (p *Peer) UpdateControlInfo(info PeerInfo) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.info.SessionID = info.SessionID
	p.info.Name = info.Name
	p.info.ListenURLs = append([]string(nil), info.ListenURLs...)
	p.info.Channels = append([]string(nil), info.Channels...)
	p.info.Features = append([]string(nil), info.Features...)
	p.info.LastSeen = time.Now().UTC()
}

func (p *Peer) Conn() Conn {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.conn
}

func (p *Peer) Close() error {
	p.mu.Lock()
	conn := p.conn
	p.conn = nil
	p.info.Connected = false
	p.mu.Unlock()
	if conn == nil {
		return nil
	}
	return conn.Close() // can take seconds, so not under the lock
}
