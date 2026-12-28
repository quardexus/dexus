// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

const (
	ProtocolName    = "dexus.p2p"
	ProtocolVersion = 1

	ChannelControl     = "p2p.control"
	ChannelPeerGossip  = "p2p.peer.gossip"
	ChannelModuleEvent = "modules.events"
	ChannelModuleRPC   = "modules.rpc"

	TypeHello           = "p2p.hello"
	TypePing            = "p2p.ping"
	TypePong            = "p2p.pong"
	TypePeerListRequest = "peer.list.request"
	TypePeerList        = "peer.list"

	BroadcastTarget = "*"
	DefaultTTL      = 8
)

// Envelope is the standard message container exchanged between p2p peers.
type Envelope struct {
	Version       int             `json:"v"`
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	Channel       string          `json:"channel"`
	From          string          `json:"from"`
	To            string          `json:"to"`
	Timestamp     time.Time       `json:"ts"`
	TTL           int             `json:"ttl"`
	CorrelationID string          `json:"correlation_id,omitempty"`
	ReplyTo       string          `json:"reply_to,omitempty"`
	Payload       json.RawMessage `json:"payload"`
	Pubkey        string          `json:"pubkey,omitempty"`
	Signature     string          `json:"signature,omitempty"`
}

// NewEnvelope builds an envelope with protocol defaults.
func NewEnvelope(from, to, channel, msgType string, payload any) (*Envelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if to == "" {
		to = BroadcastTarget
	}
	return &Envelope{
		Version:   ProtocolVersion,
		ID:        NewID("msg"),
		Type:      msgType,
		Channel:   channel,
		From:      from,
		To:        to,
		Timestamp: time.Now().UTC(),
		TTL:       DefaultTTL,
		Payload:   raw,
	}, nil
}

// DecodePayload unmarshals the envelope payload into dst.
func (e Envelope) DecodePayload(dst any) error {
	if len(e.Payload) == 0 {
		return nil
	}
	return json.Unmarshal(e.Payload, dst)
}

// Forwarded returns a copy prepared for gossip forwarding.
func (e Envelope) Forwarded() (Envelope, bool) {
	// Signed envelopes are immutable. Forwarding needs a separately signed
	// wrapper, which protocol v1 does not define.
	if e.Signature != "" {
		return Envelope{}, false
	}
	if e.TTL <= 0 {
		return Envelope{}, false
	}
	next := e
	next.TTL--
	return next, next.TTL >= 0
}

// HelloPayload is exchanged first on p2p.control.
type HelloPayload struct {
	Type            string   `json:"type"`
	Protocol        string   `json:"protocol"`
	ProtocolVersion int      `json:"protocol_version"`
	NodeID          string   `json:"node_id"`
	SessionID       string   `json:"session_id"`
	Name            string   `json:"name,omitempty"`
	DexusVersion    string   `json:"dexus_version,omitempty"`
	ListenURLs      []string `json:"listen_urls,omitempty"`
	Channels        []string `json:"channels,omitempty"`
	Features        []string `json:"features,omitempty"`
	PublicKey       string   `json:"public_key"`
}

// PingPayload carries a minimal liveness timestamp.
type PingPayload struct {
	At time.Time `json:"at"`
}

// PeerListPayload advertises known peers for seed/gossip discovery.
type PeerListPayload struct {
	Peers []PeerInfo `json:"peers"`
}

// BlobRef describes content-addressed large payloads.
type BlobRef struct {
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Filename  string `json:"filename,omitempty"`
	MediaType string `json:"media_type,omitempty"`
}

// NewID returns a compact random protocol identifier.
func NewID(prefix string) string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("p2p random id: %v", err))
	}
	if prefix == "" {
		return hex.EncodeToString(b[:])
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}
