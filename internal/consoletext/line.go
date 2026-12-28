// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package consoletext normalizes untrusted process output before it is placed
// inside a terminal user interface.
package consoletext

import (
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

const tabWidth = 4

// Line removes terminal control sequences and constrains text to a single
// visual line. Width is measured in terminal cells, not bytes or runes, so
// wide and combining characters cannot make a Lip Gloss panel grow or wrap.
func Line(text string, width int) string {
	if width <= 0 {
		return ""
	}

	text = ansi.Strip(text)
	var clean strings.Builder
	clean.Grow(len(text))
	for _, character := range text {
		switch character {
		case '\t':
			clean.WriteString(strings.Repeat(" ", tabWidth))
		case '\r', '\n':
			clean.WriteByte(' ')
		default:
			// Bare/incomplete escape bytes and the remaining C0/C1 controls
			// must never reach the terminal. They can move the cursor, clear
			// the screen, or overwrite a neighboring panel.
			if !unicode.IsControl(character) {
				clean.WriteRune(character)
			}
		}
	}

	result := clean.String()
	if ansi.StringWidth(result) <= width {
		return result
	}
	if width == 1 {
		return "…"
	}
	return ansi.Truncate(result, width, "…")
}
