// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package config

import "testing"

func TestServerExposureKeepsTokenOptional(t *testing.T) {
	for _, tc := range []struct {
		host  string
		token string
		ok    bool
	}{
		{"127.0.0.1", "", true},
		{"::1", "", true},
		{"localhost", "", true},
		{"0.0.0.0", "", true},
		{"0.0.0.0", "token", true},
	} {
		cfg := ServerConfig{Host: tc.host, Port: 33787, AdminToken: tc.token}
		if err := cfg.ValidateExposure(); (err == nil) != tc.ok {
			t.Fatalf("host=%q token=%t: err=%v", tc.host, tc.token != "", err)
		}
	}
}
