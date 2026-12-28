// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package authtoken

import "testing"

func TestInHeader(t *testing.T) {
	for _, test := range []struct {
		header, token string
		want          bool
	}{
		{"Bearer secret-123", "secret-123", true},
		{"Bearer   secret-123  ", "secret-123", true},
		{"Bearer secret-124", "secret-123", false},
		{"Bearer secret-12", "secret-123", false},
		{"Bearer secret-1234", "secret-123", false},
		{"Basic secret-123", "secret-123", false},
		{"bearer secret-123", "secret-123", false},
		{"secret-123", "secret-123", false},
		{"", "secret-123", false},
		{"Bearer ", "", false},
		{"Bearer anything", "", false},
		{"", "", false},
	} {
		if got := InHeader(test.header, test.token); got != test.want {
			t.Errorf("InHeader(%q, %q) = %t", test.header, test.token, got)
		}
	}
}
