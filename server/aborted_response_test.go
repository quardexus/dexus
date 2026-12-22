// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

package server_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/quardexus/dexus/server"
	"github.com/stretchr/testify/require"
)

const abortedResponseHelperEnv = "GO_WANT_DEXUS_ABORTED_RESPONSE_HELPER"

// The client must not take a broken-off response for a complete one.
func TestClientSeesThatAModuleBrokeOffItsResponse(t *testing.T) {
	dir := t.TempDir()
	self, err := os.Executable()
	require.NoError(t, err)
	srv, err := server.NewFromFile(filepath.Join(dir, "dexus.yml"))
	require.NoError(t, err)
	t.Cleanup(srv.Shutdown)
	srv.SetHostEnv(func(string, uint64) map[string]string { return map[string]string{abortedResponseHelperEnv: "1"} })
	argv := []string{self, "-test.run=^TestAbortedResponseHelper$"}
	require.NoError(t, srv.RegisterModuleWithLaunch("demo", "1.0.0", self, argv, dir, false, false, nil))
	require.NoError(t, srv.StartModule("demo"))
	require.Eventually(t, func() bool { return srv.ListModules()[0].Status == "running" },
		startTimeout, 25*time.Millisecond, "the module did not start")
	gateway := httptest.NewServer(srv)
	defer gateway.Close()

	read := func(path string) (int, string, error) {
		response, err := http.Get(gateway.URL + "/v1/demo/" + path)
		require.NoError(t, err)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return response.StatusCode, string(body), err
	}
	status, body, err := read("complete")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "first part, second part", body)

	status, body, err = read("broken")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "first part", body)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "the client cannot tell that the response is cut")

	status, _, err = read("complete")
	require.NoError(t, err, "the gateway goes on after the broken response")
	require.Equal(t, http.StatusOK, status)
}

func TestAbortedResponseHelper(t *testing.T) {
	if os.Getenv(abortedResponseHelperEnv) != "1" {
		return
	}
	_ = http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "first part")
		w.(http.Flusher).Flush()
		if r.URL.Path == "/broken" {
			panic(http.ErrAbortHandler)
		}
		_, _ = io.WriteString(w, ", second part")
	}))
}
