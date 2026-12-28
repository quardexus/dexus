// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type NodeConfig struct {
	DataDir      string
	Name         string
	DexusVersion string
	ListenURLs   []string
	Channels     []string
	Features     []string
	SeenLimit    int
	DefaultTTL   int
}

// Node is the local Dexus p2p participant.
type Node struct {
	id        string
	sessionID string
	cfg       NodeConfig
	router    *ChannelRouter
	blobs     *BlobStore
	identity  *nodeIdentity

	mu     sync.RWMutex
	peers  map[string]*Peer
	closed bool
}

func NewNode(cfg NodeConfig) (*Node, error) {
	if strings.TrimSpace(cfg.DataDir) == "" {
		return nil, errors.New("p2p data dir is required")
	}
	if cfg.DefaultTTL == 0 {
		cfg.DefaultTTL = DefaultTTL
	}
	if len(cfg.Channels) == 0 {
		cfg.Channels = []string{ChannelControl}
	}
	identity, err := loadOrCreateIdentity(filepath.Join(cfg.DataDir, "identity.json"))
	if err != nil {
		return nil, err
	}
	blobStore, err := NewBlobStore(filepath.Join(cfg.DataDir, "blobs"))
	if err != nil {
		return nil, err
	}
	node := &Node{
		id:        identity.fingerprint(),
		sessionID: NewID("sess"),
		cfg:       cfg,
		router:    NewChannelRouter(cfg.SeenLimit),
		blobs:     blobStore,
		identity:  identity,
		peers:     make(map[string]*Peer),
	}
	node.router.Subscribe(ChannelControl, node.handleControl)
	return node, nil
}

func (n *Node) ID() string {
	return n.id
}

func (n *Node) SessionID() string {
	return n.sessionID
}

func (n *Node) Router() *ChannelRouter {
	return n.router
}

func (n *Node) BlobStore() *BlobStore {
	return n.blobs
}

func (n *Node) HelloPayload() HelloPayload {
	return HelloPayload{
		Type:            TypeHello,
		Protocol:        ProtocolName,
		ProtocolVersion: ProtocolVersion,
		NodeID:          n.id,
		SessionID:       n.sessionID,
		Name:            n.cfg.Name,
		DexusVersion:    n.cfg.DexusVersion,
		ListenURLs:      append([]string(nil), n.cfg.ListenURLs...),
		Channels:        append([]string(nil), n.cfg.Channels...),
		Features:        append([]string(nil), n.cfg.Features...),
		PublicKey:       n.identity.publicString(),
	}
}

func (n *Node) HelloEnvelope(to string) (*Envelope, error) {
	env, err := NewEnvelope(n.id, to, ChannelControl, TypeHello, n.HelloPayload())
	if err != nil {
		return nil, err
	}
	if err := n.SignEnvelope(env); err != nil {
		return nil, err
	}
	return env, nil
}

const maxPeers = 256 // any key is let in, so their number is limited

// AddPeer makes a peer visible. It reports false for one that is refused.
func (n *Node) AddPeer(peer *Peer) bool {
	info := peer.Info()
	if info.NodeID == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	existing, ok := n.peers[info.NodeID]
	// Closing waits for the other side, so it must not hold up the node.
	if n.closed || !ok && len(n.peers) >= maxPeers {
		go peer.Close()
		return false
	}
	if ok && peer.Conn() == nil && existing.Conn() != nil {
		existing.UpdateControlInfo(info)
		return true
	}
	n.peers[info.NodeID] = peer
	if ok && existing != peer {
		go existing.Close()
	}
	return true
}

// RemovePeer closes a peer and forgets it.
func (n *Node) RemovePeer(peer *Peer) {
	n.mu.Lock()
	if id := peer.Info().NodeID; n.peers[id] == peer {
		delete(n.peers, id)
	}
	n.mu.Unlock()
	_ = peer.Close()
}

// Close ends all peer connections and refuses later ones.
func (n *Node) Close() {
	n.mu.Lock()
	n.closed = true
	var closing sync.WaitGroup
	for _, peer := range n.peers {
		closing.Go(func() { _ = peer.Close() })
	}
	n.mu.Unlock()
	closing.Wait()
}

func (n *Node) Peers() []PeerInfo {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]PeerInfo, 0, len(n.peers))
	for _, peer := range n.peers {
		out = append(out, peer.Info())
	}
	return out
}

func (n *Node) HandleEnvelope(env Envelope) bool {
	if err := VerifyEnvelope(env, time.Now()); err != nil {
		return false
	}
	return n.router.Route(env)
}

func (n *Node) Broadcast(ctx context.Context, env Envelope) {
	if env.Signature == "" {
		if err := n.SignEnvelope(&env); err != nil {
			return
		}
	}
	n.mu.RLock()
	peers := make([]*Peer, 0, len(n.peers))
	for _, peer := range n.peers {
		peers = append(peers, peer)
	}
	n.mu.RUnlock()

	for _, peer := range peers {
		conn := peer.Conn()
		if conn == nil {
			continue
		}
		_ = conn.Send(ctx, env)
	}
}

// SignEnvelope binds the complete immutable envelope to this node identity.
func (n *Node) SignEnvelope(env *Envelope) error {
	if env == nil || n.identity == nil {
		return errors.New("p2p signing identity unavailable")
	}
	env.From = n.id
	env.Pubkey = n.identity.publicString()
	env.Signature = ""
	canonical, err := canonicalEnvelope(*env)
	if err != nil {
		return err
	}
	env.Signature = n.identity.sign(canonical)
	return nil
}

// VerifyEnvelope authenticates the sender fingerprint, complete envelope and
// replay time window. Connection code must additionally bind every later
// envelope to the public key authenticated by its first hello.
func VerifyEnvelope(env Envelope, now time.Time) error {
	if env.Pubkey == "" || env.Signature == "" {
		return errors.New("unsigned p2p envelope")
	}
	pub, err := parsePublic(env.Pubkey)
	if err != nil {
		return fmt.Errorf("invalid p2p public key: %w", err)
	}
	if fingerprint(pub) != env.From {
		return errors.New("p2p sender does not match public-key fingerprint")
	}
	if env.Timestamp.IsZero() || now.Sub(env.Timestamp) > maxClockSkew || env.Timestamp.Sub(now) > maxClockSkew {
		return errors.New("p2p envelope timestamp outside replay window")
	}
	canonical, err := canonicalEnvelope(env)
	if err != nil {
		return err
	}
	if !verifySignature(env.Pubkey, canonical, env.Signature) {
		return errors.New("invalid p2p envelope signature")
	}
	return nil
}

func canonicalEnvelope(env Envelope) ([]byte, error) {
	env.Signature = ""
	return json.Marshal(env)
}

func (n *Node) handleControl(env Envelope) {
	switch env.Type {
	case TypeHello:
		if VerifyEnvelope(env, time.Now()) != nil {
			return
		}
		var hello HelloPayload
		if env.DecodePayload(&hello) != nil || hello.Protocol != ProtocolName ||
			hello.ProtocolVersion != ProtocolVersion || hello.NodeID == "" ||
			hello.NodeID != env.From || hello.PublicKey != env.Pubkey || hello.SessionID == "" {
			return
		}
		n.AddPeer(NewPeer(PeerInfo{
			NodeID:     hello.NodeID,
			SessionID:  hello.SessionID,
			Name:       hello.Name,
			ListenURLs: append([]string(nil), hello.ListenURLs...),
			Channels:   append([]string(nil), hello.Channels...),
			Features:   append([]string(nil), hello.Features...),
			LastSeen:   time.Now().UTC(),
		}, nil))
	}
}
