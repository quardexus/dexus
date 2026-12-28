// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"time"
)

// Status is everything the owner of this device manages.
type Status struct {
	ID       NodeID        `json:"id"`
	Short    string        `json:"short"`
	Address  string        `json:"address,omitempty"` // where this device listens
	Contours []Overview    `json:"contours"`
	Links    []LinkState   `json:"links"`
	Requests []JoinRequest `json:"requests"` // devices waiting to be let in
	Joining  []JoinState   `json:"joining"`  // contours this device asked to enter
}

// Status returns the state of this device in all contours.
func (n *Node) Status() Status {
	s := Status{ID: n.id, Short: n.id.Short(), Contours: []Overview{}, Links: n.Links(), Requests: n.JoinRequests(), Joining: n.Joining()}
	n.mu.Lock()
	if n.listener != nil {
		s.Address = n.listener.Addr().String()
	}
	n.mu.Unlock()
	for _, id := range n.Contours() {
		if o, err := n.Overview(id); err == nil {
			s.Contours = append(s.Contours, o)
		}
	}
	if s.Links == nil {
		s.Links = []LinkState{}
	}
	return s
}

const maxRequestBytes = 1 << 20

// Handler serves the management interface of a node. Whoever mounts it
// decides who may reach it: it is meant for the owner of the device only.
func (n *Node) Handler() http.Handler {
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, value any, err error) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errNoContour) || errors.Is(err, errNoIntent) || errors.Is(err, errNoNode) {
				status = http.StatusNotFound
			}
			w.WriteHeader(status)
			value = map[string]string{"error": err.Error()}
		}
		_ = json.NewEncoder(w).Encode(value)
	}
	type request struct {
		Name    string   `json:"name"`
		Device  string   `json:"device"`
		Invite  string   `json:"invite"`
		Accept  *bool    `json:"accept"` // join: nothing means yes
		Contour string   `json:"contour"`
		ID      string   `json:"id"`
		Sum     string   `json:"sum"`
		Node    NodeID   `json:"node"`
		Rights  []string `json:"rights"`
		History bool     `json:"history"`
		Addr    string   `json:"addr"`
		Addrs   []string `json:"addrs"`
		Links   string   `json:"links"`
		On      bool     `json:"on"`
		Text    string   `json:"text"`
		Task    Task     `json:"task"`
		Call    Call     `json:"call"`
		Wait    int      `json:"wait"` // seconds
	}
	// ask reads at once or orders and waits a little for the answer.
	ask := func(r *http.Request, contour string, in request) (any, error) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(min(max(in.Wait, 1), 300))*time.Second)
		defer cancel()
		effect, _, err := n.o.Host.Plan(in.Node, in.Call)
		if err != nil {
			return nil, err
		}
		if effect == EffectRead {
			result, err := n.Read(ctx, contour, Action{Node: in.Node, Call: in.Call, Agent: "owner"})
			return IntentState{State: StateOK, Receipt: &Receipt{State: StateOK, Result: result}}, err
		}
		return n.Order(ctx, contour, Action{Node: in.Node, Call: in.Call, Agent: "owner"}, true)
	}
	post := func(path string, do func(r *http.Request, in request) (any, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			var in request
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
			if err == nil && len(raw) > 0 {
				err = json.Unmarshal(raw, &in)
			}
			var out any
			if err == nil {
				out, err = do(r, in)
			}
			if out == nil {
				out = map[string]bool{"ok": true}
			}
			reply(w, out, err)
		})
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { reply(w, n.Status(), nil) })
	mux.HandleFunc("GET /contours/{contour}/tasks/{task}", func(w http.ResponseWriter, r *http.Request) {
		t, err := n.TaskOf(r.PathValue("contour"), r.PathValue("task"))
		reply(w, t, err)
	})
	mux.HandleFunc("GET /contours/{contour}/history", func(w http.ResponseWriter, r *http.Request) {
		h, err := n.History(r.PathValue("contour"), NodeID(r.URL.Query().Get("node")), r.URL.Query().Get("resource"))
		reply(w, h, err)
	})
	post("/found", func(_ *http.Request, in request) (any, error) {
		id, err := n.Found(in.Name, in.Device)
		return map[string]string{"contour": id}, err
	})
	post("/join", func(_ *http.Request, in request) (any, error) {
		id, err := n.Join(in.Invite, in.Device, runtime.GOOS+"/"+runtime.GOARCH, in.Accept == nil || *in.Accept)
		return map[string]string{"contour": id}, err
	})
	post("/join/cancel", func(_ *http.Request, in request) (any, error) { n.CancelJoin(in.Contour); return nil, nil })
	post("/links", func(_ *http.Request, in request) (any, error) { return nil, n.AddLink(in.Addr) })
	post("/links/remove", func(_ *http.Request, in request) (any, error) { return nil, n.RemoveLink(in.Addr) })
	post("/requests/admit", func(_ *http.Request, in request) (any, error) { return nil, n.Admit(in.ID, in.Rights, in.History) })
	post("/requests/refuse", func(_ *http.Request, in request) (any, error) { return nil, n.Refuse(in.ID) })
	of := func(action string, do func(contour string, in request) (any, error)) {
		post("/contours/{contour}/"+action, func(r *http.Request, in request) (any, error) { return do(r.PathValue("contour"), in) })
	}
	of("invite", func(c string, in request) (any, error) {
		addrs := in.Addrs
		if len(addrs) == 0 {
			addrs = n.o.Addresses()
		}
		text, expires, err := n.Invite(c, addrs)
		return map[string]any{"invite": text, "expires": expires, "addrs": cleanAddresses(addrs)}, err
	})
	of("configure", func(c string, in request) (any, error) { return nil, n.Configure(c, in.Name, in.Links) })
	of("accept", func(c string, in request) (any, error) { return nil, n.Accept(c, in.On) })
	of("expel", func(c string, in request) (any, error) { return nil, n.Expel(c, in.Node) })
	of("permit", func(c string, in request) (any, error) { return nil, n.Permit(c, in.Node, in.Rights) })
	of("hand", func(c string, in request) (any, error) { return nil, n.Hand(c, in.Node) })
	of("leave", func(c string, _ request) (any, error) { return nil, n.Leave(c) })
	of("loss", func(c string, _ request) (any, error) { return nil, n.AcceptLoss(c) })
	of("approve", func(c string, in request) (any, error) { return nil, n.Approve(c, in.ID, in.Sum, in.On) })
	of("decide", func(c string, in request) (any, error) { return nil, n.Decide(c, in.ID, in.On) })
	of("recall", func(c string, in request) (any, error) { return nil, n.Recall(c, in.ID) })
	post("/contours/{contour}/order", func(r *http.Request, in request) (any, error) { return ask(r, r.PathValue("contour"), in) })
	of("tasks", func(c string, in request) (any, error) { return n.Give(c, in.Task) })
	of("tasks/cancel", func(c string, in request) (any, error) { return nil, n.Cancel(c, in.ID, in.Text) })
	return mux
}
