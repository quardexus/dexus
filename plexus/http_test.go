// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package plexus

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func (d *device) post(t *testing.T, path, body string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	d.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	out := map[string]any{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s: %q", path, w.Body.String())
	}
	return w.Code, out
}

func (d *device) status(t *testing.T) Status {
	t.Helper()
	w := httptest.NewRecorder()
	d.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	var s Status
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	return s
}

// The whole admission as the screens do it.
func TestManagementInterface(t *testing.T) {
	inBubble(t, func(t *testing.T, f *fixture) {
		a, b := f.device("a"), f.device("b")
		if s := a.status(t); len(s.Contours)+len(s.Links)+len(s.Requests)+len(s.Joining) != 0 || s.ID != a.ID() {
			t.Fatalf("a fresh device: %+v", s)
		}
		if code, _ := a.post(t, "/found", `{"name":"","device":"a"}`); code != http.StatusBadRequest {
			t.Fatalf("a contour without a name: %d", code)
		}
		_, out := a.post(t, "/found", `{"name":"Home","device":"PC"}`)
		f.contour = out["contour"].(string)
		code, out := a.post(t, "/contours/"+f.contour+"/invite", `{}`)
		if code != http.StatusOK {
			t.Fatalf("%d %v", code, out)
		}
		invite, _ := json.Marshal(map[string]string{"invite": out["invite"].(string), "device": "Laptop"})
		if code, out = b.post(t, "/join", string(invite)); code != http.StatusOK {
			t.Fatalf("%d %v", code, out)
		}
		f.eventually("the request is shown", func() bool { return len(a.status(t).Requests) == 1 && b.status(t).Joining[0].Code != "" })
		r := a.status(t).Requests[0]
		if r.Name != "Laptop" || r.Code != b.status(t).Joining[0].Code {
			t.Fatalf("%+v and %+v", r, b.status(t).Joining)
		}
		if code, out = a.post(t, "/requests/admit", `{"id":"`+r.ID+`","rights":["command","execute","compute","approve","read"],"history":true}`); code != http.StatusOK {
			t.Fatalf("%d %v", code, out)
		}
		f.eventually("both see two devices", func() bool {
			s, r := a.status(t), b.status(t)
			return len(s.Contours) == 1 && len(s.Contours[0].Nodes) == 2 && len(r.Contours) == 1 && len(r.Contours[0].Nodes) == 2
		})
		if code, _ = b.post(t, "/contours/"+f.contour+"/configure", `{"links":"sticky"}`); code != http.StatusBadRequest {
			t.Fatalf("somebody else than the keeper changed the policy: %d", code)
		}
		if code, _ = a.post(t, "/contours/nothing/accept", `{"on":true}`); code != http.StatusNotFound {
			t.Fatalf("a missing contour: %d", code)
		}
		if code, _ = a.post(t, "/links", `{"addr":"not an address"}`); code != http.StatusBadRequest {
			t.Fatalf("a bad address: %d", code)
		}
		if code, _ = a.post(t, "/found", `{broken`); code != http.StatusBadRequest {
			t.Fatalf("broken JSON: %d", code)
		}
	})
}
