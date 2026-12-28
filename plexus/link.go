// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	protocolName     = "plexus/1"
	handshakeTimeout = 15 * time.Second
	maxHeadBytes     = 32 << 20 // the list of devices grows with the square of the admissions
	maxPayloadBytes  = 16 << 20
	maxQueueBytes    = 64 << 20
	pieceBytes       = 64 << 10
	// A connection of a key nobody knows may only introduce itself.
	maxStrangerMessage = 256 << 10
	maxStrangerBytes   = 4 << 20
)

// link is one authenticated connection to another node.
type link struct {
	n      *Node
	conn   *tls.Conn
	in     *bufio.Reader
	peer   NodeID
	dialed bool // this node opened it
	addr   string
	since  time.Time

	mu     sync.Mutex
	queue  [][]byte
	queued int
	ready  chan struct{}
	closed chan struct{}
	reason string

	has     map[string]bool         // contours the other side has too, guarded by the node's lock
	joining map[string]chan message // answers to the join requests of this node, by their id
	once    sync.Once
	free    atomic.Bool // a member, or somebody this device turned to: no limits of a stranger
	read    int
}

// certificate proves the node key to the other side of a connection. It says
// nothing else about the node.
func certificate(s Signer) (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "plexus"},
		NotBefore: time.Unix(0, 0), NotAfter: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, s.Public(), tlsSigner{s})
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: tlsSigner{s}}, nil
}

func (n *Node) tlsConfig(expect NodeID) *tls.Config {
	return &tls.Config{Certificates: []tls.Certificate{n.cert}, MinVersion: tls.VersionTLS13, NextProtos: []string{protocolName},
		ClientAuth: tls.RequireAnyClientCert, SessionTicketsDisabled: true,
		// Names and authorities mean nothing here: the key is the identity.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			id, err := peerOf(state)
			if err == nil && state.NegotiatedProtocol != protocolName {
				err = errors.New("plexus: the other side speaks another protocol")
			}
			if err == nil && id == n.id {
				err = errSelf
			}
			if err == nil && expect != "" && id != expect {
				err = errors.New("plexus: another device answers at this address")
			}
			return err
		}}
}

var errSelf = errors.New("plexus: this address leads back to this device")

func peerOf(state tls.ConnectionState) (NodeID, error) {
	if len(state.PeerCertificates) != 1 {
		return "", errors.New("plexus: the other side has no key")
	}
	key, ok := state.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	if !ok {
		return "", errors.New("plexus: the other side has a key of another kind")
	}
	return IDOf(key), nil
}

// open runs the handshake and returns a connection that is not used yet.
func (n *Node) open(ctx context.Context, raw net.Conn, addr string, expect NodeID, dialed bool) (*link, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	conn := tls.Server(raw, n.tlsConfig(expect))
	if dialed {
		conn = tls.Client(raw, n.tlsConfig(expect))
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	peer, err := peerOf(conn.ConnectionState())
	if err != nil {
		_ = raw.Close()
		return nil, err
	}
	l := &link{n: n, conn: conn, in: bufio.NewReaderSize(conn, 1<<16), peer: peer, dialed: dialed, addr: addr, since: time.Now(),
		ready: make(chan struct{}, 1), closed: make(chan struct{}), has: map[string]bool{}, joining: map[string]chan message{}}
	l.free.Store(dialed)
	return l, nil
}

// binding is unique to this connection: a code made from it cannot be shown
// by somebody in the middle.
func (l *link) binding() []byte {
	state := l.conn.ConnectionState()
	out, err := state.ExportKeyingMaterial("EXPORTER-plexus-pairing", nil, 32)
	if err != nil {
		return nil
	}
	return out
}

// message is everything nodes say to each other on a link.
type message struct {
	T       string            `json:"t"`
	Contour string            `json:"c,omitempty"`
	Books   map[string]place  `json:"books,omitempty"` // hello: where the membership of each contour is
	Rev     uint64            `json:"rev,omitempty"`
	Docs    []signed          `json:"docs,omitempty"`
	Feed    string            `json:"f,omitempty"`
	N       uint64            `json:"n,omitempty"`
	Heads   map[string]uint64 `json:"heads,omitempty"`
	Records []record          `json:"recs,omitempty"`
	Done    bool              `json:"done,omitempty"`
	Beats   map[NodeID]uint64 `json:"beats,omitempty"`
	Sigs    map[NodeID][]byte `json:"sigs,omitempty"` // of the beats, each by its device
	Packet  *packet           `json:"p,omitempty"`
	Join    *joinRequest      `json:"join,omitempty"`
	Req     string            `json:"req,omitempty"` // the join request this is an answer to
	Text    string            `json:"text,omitempty"`
	payload []byte
}

// expectJoin receives the answers to one join request until the returned
// function is called.
func (l *link) expectJoin(id string) (<-chan message, func()) {
	answers := make(chan message, 8)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.joining[id] = answers
	return answers, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.joining, id)
	}
}

func (l *link) answerJoin(m message) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, answers := range l.joining {
		if m.Req == id || m.Req == "" { // a keeper of an earlier version does not say which
			select {
			case answers <- m:
			default:
			}
		}
	}
}

// place is the last entry of a membership book.
type place struct {
	Rev  uint64 `json:"n"`
	Head string `json:"h"`
}

// send queues a message. It never blocks: a neighbour that cannot keep up
// loses the link and catches up from the journal later.
func (l *link) send(m message) {
	head, err := json.Marshal(m)
	if err != nil {
		l.close("cannot encode " + m.T)
		return
	}
	frame := make([]byte, 8, 8+len(head)+len(m.payload))
	binary.BigEndian.PutUint32(frame[0:], uint32(len(head)))
	binary.BigEndian.PutUint32(frame[4:], uint32(len(m.payload)))
	frame = append(append(frame, head...), m.payload...)
	l.mu.Lock()
	l.queue = append(l.queue, frame)
	l.queued += len(frame)
	full := l.queued > maxQueueBytes
	l.mu.Unlock()
	if full {
		l.close("the other side does not keep up")
	}
	select {
	case l.ready <- struct{}{}:
	default:
	}
}

func (l *link) writeLoop() {
	for {
		l.mu.Lock()
		queue := l.queue
		l.queue, l.queued = nil, 0
		l.mu.Unlock()
		for _, frame := range queue {
			for len(frame) > 0 { // a slow line is not a dead one
				_ = l.conn.SetWriteDeadline(time.Now().Add(l.n.o.Patience))
				n, err := l.conn.Write(frame[:min(len(frame), pieceBytes)])
				if err != nil {
					l.close(err.Error())
					return
				}
				frame = frame[n:]
			}
		}
		if len(queue) > 0 {
			continue
		}
		select {
		case <-l.ready:
		case <-l.closed:
			return
		}
	}
}

func (l *link) receive(patience time.Duration) (message, error) {
	var m message
	var size [8]byte
	_ = l.conn.SetReadDeadline(time.Now().Add(patience))
	if _, err := io.ReadFull(l.in, size[:]); err != nil {
		return m, err
	}
	head, payload := binary.BigEndian.Uint32(size[0:]), binary.BigEndian.Uint32(size[4:])
	if head > maxHeadBytes || payload > maxPayloadBytes {
		return m, errors.New("plexus: a message is too long")
	}
	if l.read += int(head + payload); !l.free.Load() && (head > maxStrangerMessage || payload > 0 || l.read > maxStrangerBytes) {
		return m, errors.New("plexus: too much from an unknown device")
	}
	buf := make([]byte, head+payload)
	for at := 0; at < len(buf); at += pieceBytes {
		if at > 0 && l.free.Load() {
			_ = l.conn.SetReadDeadline(time.Now().Add(patience))
			l.n.hearing(l)
		}
		if _, err := io.ReadFull(l.in, buf[at:min(at+pieceBytes, len(buf))]); err != nil {
			return m, err
		}
	}
	if err := json.Unmarshal(buf[:head], &m); err != nil {
		return m, err
	}
	m.payload = buf[head:]
	return m, nil
}

func (l *link) close(reason string) {
	l.once.Do(func() {
		l.mu.Lock()
		l.reason = reason
		l.mu.Unlock()
		close(l.closed)
		_ = l.conn.NetConn().Close() // no polite goodbye: the other side may be gone
	})
}

func (l *link) alive() bool {
	select {
	case <-l.closed:
		return false
	default:
		return true
	}
}
