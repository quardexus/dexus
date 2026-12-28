// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package consoletext

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLineRemovesTerminalControls(t *testing.T) {
	input := "\x1b[2J\x1b[Hleft\rright\nnext\tvalue\b\x7f"
	output := Line(input, 80)

	assert.Equal(t, "left right next    value", output)
	assert.NotContains(t, output, "\x1b")
	for _, character := range output {
		require.False(t, character == '\r' || character == '\n' || character == '\t' || character == '\b')
	}
}

func TestLineRemovesOSCLinks(t *testing.T) {
	input := "\x1b]8;;https://example.invalid\x1b\\click\x1b]8;;\x1b\\"
	assert.Equal(t, "click", Line(input, 80))
}

func TestLineConstrainsTerminalCellWidth(t *testing.T) {
	output := Line(strings.Repeat("界", 8), 6)

	assert.LessOrEqual(t, ansi.StringWidth(output), 6)
	assert.True(t, strings.HasSuffix(output, "…"))
}

func TestLineHandlesSmallAndInvalidWidths(t *testing.T) {
	assert.Empty(t, Line("text", 0))
	assert.Equal(t, "…", Line("界", 1))
}
