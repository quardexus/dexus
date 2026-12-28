// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"context"
	"net/http"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// WebSocketTransport carries p2p envelopes over the existing HTTP server.
type WebSocketTransport struct{}

func NewWebSocketTransport() *WebSocketTransport {
	return &WebSocketTransport{}
}

func (t *WebSocketTransport) Name() string {
	return "websocket"
}

func (t *WebSocketTransport) Dial(ctx context.Context, url string) (Conn, error) {
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	return &wsConn{conn: conn, remoteAddr: url}, nil
}

// localOriginPatterns restricts browser WebSocket upgrades to loopback origins,
// blocking cross-site WebSocket hijacking (CSWSH) from arbitrary web origins.
// Go-to-Go peer dials send no Origin header and are therefore unaffected.
var localOriginPatterns = []string{
	"localhost",
	"localhost:*",
	"127.0.0.1",
	"127.0.0.1:*",
	"[::1]",
	"[::1]:*",
}

func (t *WebSocketTransport) Accept(w http.ResponseWriter, r *http.Request) (Conn, error) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: localOriginPatterns,
	})
	if err != nil {
		return nil, err
	}
	return &wsConn{conn: conn, remoteAddr: r.RemoteAddr}, nil
}

type wsConn struct {
	conn       *websocket.Conn
	remoteAddr string
}

func (c *wsConn) Send(ctx context.Context, env Envelope) error {
	return wsjson.Write(ctx, c.conn, env)
}

func (c *wsConn) Receive(ctx context.Context) (Envelope, error) {
	var env Envelope
	err := wsjson.Read(ctx, c.conn, &env)
	return env, err
}

func (c *wsConn) Close() error {
	return c.conn.Close(websocket.StatusNormalClosure, "")
}

func (c *wsConn) RemoteAddr() string {
	return c.remoteAddr
}

func (c *wsConn) Transport() string {
	return "websocket"
}
