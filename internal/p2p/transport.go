// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package p2p

import (
	"context"
	"net/http"
)

// Conn is one persistent peer link carrying multiplexed envelopes.
type Conn interface {
	Send(context.Context, Envelope) error
	Receive(context.Context) (Envelope, error)
	Close() error
	RemoteAddr() string
	Transport() string
}

// Transport creates inbound and outbound p2p connections.
type Transport interface {
	Name() string
	Dial(context.Context, string) (Conn, error)
	Accept(http.ResponseWriter, *http.Request) (Conn, error)
}
