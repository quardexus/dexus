// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/quardexus/dexus/plexus"
)

// PlexusOptions describes this Dexus as a device of the peer-to-peer layer.
type PlexusOptions struct {
	plexus.Options
	// Listen is the address other devices connect to; empty accepts nobody.
	Listen string
	// Manage opens the management interface at /v1/plexus of this Dexus.
	Manage bool
}

// OpenPlexus starts the peer-to-peer layer. Without a host of its own the
// device offers the modules of this Dexus. It stops with Shutdown.
func (s *Server) OpenPlexus(o PlexusOptions) (*plexus.Node, error) {
	if s.inner.Plexus() != nil {
		return nil, errors.New("plexus is already running")
	}
	if o.Host == nil {
		o.Host = NewModuleHost(s)
	}
	if o.Addresses == nil {
		o.Addresses = func() []string { return LocalAddresses(o.Listen) }
	}
	node, err := plexus.New(o.Options)
	if err != nil {
		return nil, err
	}
	if o.Listen != "" {
		listener, err := net.Listen("tcp", o.Listen)
		if err == nil {
			err = node.Serve(listener)
		}
		if err != nil {
			node.Close()
			return nil, fmt.Errorf("plexus cannot listen on %s: %w", o.Listen, err)
		}
	}
	s.inner.SetPlexus(node, o.Manage)
	return node, nil
}

// ClosePlexus stops the peer-to-peer layer; the modules stay.
func (s *Server) ClosePlexus() { s.inner.ClosePlexus() }

// Plexus returns the running peer-to-peer node, or nil.
func (s *Server) Plexus() *plexus.Node { return s.inner.Plexus() }

// PlexusHandler serves the management interface under prefix.
func (s *Server) PlexusHandler(prefix string) http.Handler {
	return http.StripPrefix(prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		node := s.inner.Plexus()
		if node == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "plexus is off on this device"})
			return
		}
		node.Handler().ServeHTTP(w, r)
	}))
}

// LocalAddresses lists the addresses of this computer with the port of a
// listener, the likeliest ones to be reachable first.
func LocalAddresses(listen string) []string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "0" {
		return nil
	}
	if ip := net.ParseIP(host); host != "" && (ip == nil || !ip.IsUnspecified()) {
		return []string{listen}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out, later []string
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.IsLoopback() || n.IP.IsLinkLocalUnicast() || n.IP.IsMulticast() {
			continue
		}
		addr := net.JoinHostPort(n.IP.String(), port)
		if n.IP.To4() != nil {
			out = append(out, addr)
		} else {
			later = append(later, addr)
		}
	}
	return append(out, later...)
}

// ModuleHost lets the members of a contour look after the modules of a Dexus.
type ModuleHost struct{ s *Server }

// NewModuleHost returns the host of a Dexus without an embedding application.
func NewModuleHost(s *Server) *ModuleHost { return &ModuleHost{s} }

type moduleArgs struct {
	Name string `json:"name"`
}

func moduleCall(call plexus.Call) (string, error) {
	var a moduleArgs
	if len(call.Args) > 0 {
		if err := json.Unmarshal(call.Args, &a); err != nil {
			return "", err
		}
	}
	if a.Name == "" && call.Tool != "modules.list" {
		return "", errors.New("name of the module is required")
	}
	return a.Name, nil
}

// Plan implements plexus.Host.
func (h *ModuleHost) Plan(_ plexus.NodeID, call plexus.Call) (string, []string, error) {
	name, err := moduleCall(call)
	if err != nil {
		return "", nil, err
	}
	switch call.Tool {
	case "modules.list", "modules.logs":
		return plexus.EffectRead, nil, nil
	case "modules.start", "modules.stop":
		return plexus.EffectWrite, []string{"module:" + name}, nil
	}
	return "", nil, fmt.Errorf("unknown tool %q; this Dexus offers modules.list, modules.logs, modules.start and modules.stop", call.Tool)
}

func (h *ModuleHost) module(name string) (ModuleInfo, bool) {
	list := h.s.ListModules()
	k := slices.IndexFunc(list, func(m ModuleInfo) bool { return m.Name == name })
	if k < 0 {
		return ModuleInfo{}, false
	}
	return list[k], true
}

func running(m ModuleInfo) bool { return m.Status == "running" || m.Status == "starting" }

// Look implements plexus.Host.
func (h *ModuleHost) Look(_ context.Context, resource string) string {
	m, ok := h.module(strings.TrimPrefix(resource, "module:"))
	if !ok {
		return "absent"
	}
	return "version " + m.Version // that it runs is no state a copy of the disk could bring back
}

// Done implements plexus.Host.
func (h *ModuleHost) Done(_ context.Context, call plexus.Call) int {
	name, err := moduleCall(call)
	m, ok := h.module(name)
	if err != nil || !ok {
		return plexus.CannotTell
	}
	if running(m) == (call.Tool == "modules.start") {
		return plexus.Happened
	}
	return plexus.NotHappened
}

type moduleView struct {
	Name      string     `json:"name"`
	Version   string     `json:"version,omitempty"`
	Status    string     `json:"status"`
	StartTime *time.Time `json:"start_time,omitempty"`
	LastError string     `json:"last_error,omitempty"`
}

const startPatience = 2 * time.Minute

// started waits until a module runs or has failed. One that needs longer is not
// a failure.
func (h *ModuleHost) started(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, startPatience)
	defer cancel()
	for {
		m, ok := h.module(name)
		if !ok || m.Status != "starting" {
			if ok && running(m) {
				return nil
			}
			return fmt.Errorf("the module did not start: %s", cmp.Or(m.LastError, m.Status, "it is gone"))
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return nil
		}
	}
}

// Execute implements plexus.Host.
func (h *ModuleHost) Execute(ctx context.Context, _ plexus.Caller, call plexus.Call) plexus.Outcome {
	name, err := moduleCall(call)
	if err != nil {
		return plexus.Outcome{Error: err.Error()}
	}
	var result any = map[string]bool{"ok": true}
	switch call.Tool {
	case "modules.list":
		list := []moduleView{} // parameters and arguments may hold passwords
		for _, m := range h.s.ListModules() {
			list = append(list, moduleView{m.Name, m.Version, m.Status, m.StartTime, m.LastError})
		}
		result = list
	case "modules.logs":
		result = h.s.GetLogs(name)
	case "modules.start":
		if err = h.s.StartModule(name); err == nil {
			err = h.started(ctx, name)
		}
	case "modules.stop":
		err = h.s.StopModule(name)
	default:
		err = fmt.Errorf("unknown tool %q", call.Tool)
	}
	if err != nil {
		return plexus.Outcome{Error: err.Error(), Changed: call.Tool == "modules.stop"}
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return plexus.Outcome{Error: err.Error()}
	}
	return plexus.Outcome{Result: raw}
}

// CanCarry implements plexus.Host: a Dexus alone has no model to think with.
func (h *ModuleHost) CanCarry(plexus.Task) bool { return false }

// Carry implements plexus.Host.
func (h *ModuleHost) Carry(ctx context.Context, _ *plexus.Run) { <-ctx.Done() }

// Infer implements plexus.Host.
func (h *ModuleHost) Infer(context.Context, plexus.Caller, json.RawMessage, func(string)) (json.RawMessage, error) {
	return nil, errors.New("this device has no models")
}

// Blob implements plexus.Host.
func (h *ModuleHost) Blob(context.Context, plexus.Caller, string) (plexus.Blob, error) {
	return nil, errors.New("this device offers no content")
}

// Changed implements plexus.Host.
func (h *ModuleHost) Changed(string) {}
