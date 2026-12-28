// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package modules

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExistingLineWriterStopsPassthroughWhenTUIOpens(t *testing.T) {
	manager := &Manager{}
	instance := &ModuleInstance{}
	var terminal bytes.Buffer
	writer := &lineWriter{instance: instance, manager: manager, passthru: &terminal}

	_, err := writer.Write([]byte("before\n"))
	require.NoError(t, err)
	assert.Equal(t, "before\n", terminal.String())

	manager.SetTUIMode(true)
	_, err = writer.Write([]byte("inside tui\n"))
	require.NoError(t, err)
	assert.Equal(t, "before\n", terminal.String(), "module output must not paint over an active TUI")

	manager.SetTUIMode(false)
	_, err = writer.Write([]byte("after\n"))
	require.NoError(t, err)
	assert.Equal(t, "before\nafter\n", terminal.String())
	assert.Len(t, instance.LogLines, 3, "suppressed passthrough must remain available in the log panel")
}
