// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus
package modules

// HTTP readiness, process readiness, timeout/cancellation and generation
// fences use local in-process mocks; no native process support is inferred.
import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/quardexus/dexus/internal/config"
)

func policyInstance(t *testing.T, endpoint string) (*Manager, *ModuleInstance, context.Context) {
	t.Helper()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(endpoint, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	value, _ := strconv.Atoi(port)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	i := &ModuleInstance{Name: "test", Status: StatusStarting, Port: value, ctx: ctx, cancel: cancel, RuntimePolicy: &config.RuntimePolicy{ReadinessKind: "http", ReadinessPath: "/health", ReadinessTimeoutMS: 150, AppDir: t.TempDir()}}
	return &Manager{modules: map[string]*ModuleInstance{"test": i}}, i, ctx
}

func TestStructuredReadinessHTTPContractAndTimeout(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNoContent, http.StatusFound, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var calls atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/health" || r.Method != http.MethodGet {
					t.Errorf("unexpected readiness request %s %s", r.Method, r.URL.Path)
				}
				calls.Add(1)
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(status)
			}))
			defer srv.Close()
			m, i, ctx := policyInstance(t, srv.URL)
			m.waitStructuredModuleReady(ctx, i)
			if calls.Load() == 0 {
				t.Fatal("no HTTP readiness probe")
			}
			if status >= 200 && status < 300 {
				if i.Status != StatusRunning || ctx.Err() != nil {
					t.Fatal("successful health did not become ready")
				}
			} else if i.Status != StatusError || !i.readinessFailed || ctx.Err() == nil || !strings.Contains(i.LastError, "timeout") {
				t.Fatal("failed health did not cancel the process and retain reason")
			}
		})
	}
}

func TestStructuredReadinessCancellationProcessAndGeneration(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer srv.Close()
	m, i, ctx := policyInstance(t, srv.URL)
	i.cancel()
	m.waitStructuredModuleReady(ctx, i)
	if i.Status != StatusStarting || i.readinessFailed {
		t.Fatal("cancelled probe fabricated failure/success")
	}
	m, i, ctx = policyInstance(t, srv.URL)
	i.RuntimePolicy.ReadinessKind = "process"
	i.RuntimePolicy.ReadinessPath = ""
	m.waitStructuredModuleReady(ctx, i)
	if i.Status != StatusRunning {
		t.Fatal("process readiness needs no network response")
	}
	m, i, ctx = policyInstance(t, srv.URL)
	replacement := &ModuleInstance{Name: "test", Status: StatusStarting}
	m.modules["test"] = replacement
	m.waitStructuredModuleReady(ctx, i)
	if i.Status != StatusStarting || replacement.Status != StatusStarting {
		t.Fatal("old generation changed current status")
	}
}

func TestStructuredEnvironmentReferencesHaveHostValues(t *testing.T) {
	root := filepath.Join(t.TempDir(), "app directory")
	i := &ModuleInstance{Name: "demo", Port: 34567, WorkDir: filepath.Join(root, "nested"), InitToken: "secret", Environment: map[string]string{"DATA_HOME": "untrusted"}, HostEnvironment: map[string]string{"MULTIDEX_APP_NAME": "demo"}, RuntimePolicy: &config.RuntimePolicy{AppDir: root, EnvRefs: map[string]string{"DATA_HOME": "host.app_dir", "LISTEN_PORT": "host.port", "PACKAGE": "host.app_name", "MULTIDEX_APP_NAME": "host.app_dir"}}}
	values := map[string]string{}
	for _, item := range new(Manager).moduleEnvironment(i) {
		key, value, ok := strings.Cut(item, "=")
		if ok {
			values[key] = value
		}
	}
	if values["DATA_HOME"] != root || values["LISTEN_PORT"] != "34567" || values["PACKAGE"] != "demo" || values["MULTIDEX_APP_NAME"] != "demo" || values["PORT"] != "34567" || values[initTokenEnv] != "secret" {
		t.Fatal("host reference or reserved environment changed")
	}
}
