// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package consolekit defines the cross-platform terminal display contract
// shared by Dexus, Multidex, and packaged modules. It intentionally has no TUI
// dependency: modules can inspect the environment or manifest declaration
// without importing Bubble Tea.
package consolekit

import (
	"fmt"
	"os"
	"strings"
)

const (
	SchemaVersion = 1

	ModeHost   = "host"
	ModeNative = "native"

	RendererPseudographic = "pseudographic"
	RendererPlain         = "plain"

	// EnvConsole tells a child module that it is running under a console host.
	EnvConsole = "DEXUS_CONSOLE"
	// EnvRenderer selects the terminal renderer requested by the host.
	EnvRenderer = "DEXUS_RENDERER"
)

// Declaration is the optional manifest.json "console" section. Its absence
// means that the host exposes lifecycle controls only. Native mode means the
// package implements its own interactive terminal UI; Args are appended to
// the module command when the operator enters that UI. Host mode remains
// readable for schema-1 packages, but it is lifecycle-only and does not claim
// an interactive module interface.
type Declaration struct {
	Schema   int      `json:"schema" yaml:"schema"`
	Mode     string   `json:"mode" yaml:"mode"`
	Renderer string   `json:"renderer" yaml:"renderer"`
	Args     []string `json:"args,omitempty" yaml:"args,omitempty"`
}

func DefaultDeclaration() *Declaration {
	return &Declaration{Schema: SchemaVersion, Mode: ModeHost, Renderer: RendererPseudographic}
}

func (declaration Declaration) Validate() error {
	if declaration.Schema != SchemaVersion {
		return fmt.Errorf("console schema must be %d", SchemaVersion)
	}
	if declaration.Mode != ModeHost && declaration.Mode != ModeNative {
		return fmt.Errorf("console mode must be %q or %q", ModeHost, ModeNative)
	}
	if declaration.Renderer != RendererPseudographic && declaration.Renderer != RendererPlain {
		return fmt.Errorf("console renderer must be %q or %q", RendererPseudographic, RendererPlain)
	}
	if declaration.Mode == ModeNative && len(declaration.Args) == 0 {
		return fmt.Errorf("native console mode requires at least one argument")
	}
	if declaration.Mode == ModeHost && len(declaration.Args) != 0 {
		return fmt.Errorf("host console mode cannot declare native arguments")
	}
	for index, argument := range declaration.Args {
		if strings.ContainsRune(argument, 0) {
			return fmt.Errorf("console argument %d contains a NUL byte", index+1)
		}
		if len(argument) > 32768 {
			return fmt.Errorf("console argument %d is too long", index+1)
		}
	}
	return nil
}

// Interactive reports whether the package explicitly supplies a terminal UI.
// A legacy host declaration is deliberately false: the generic lifecycle
// screen is not the module's interface.
func (declaration Declaration) Interactive() bool {
	return declaration.Mode == ModeNative && len(declaration.Args) > 0
}

// EnableEnvironment marks subsequently started child processes as running
// under the shared pseudographic host. It is process-local and never persists
// a machine-wide setting.
func EnableEnvironment() {
	_ = os.Setenv(EnvConsole, "1")
	_ = os.Setenv(EnvRenderer, RendererPseudographic)
}

func Active() bool { return os.Getenv(EnvConsole) == "1" }

func Renderer() string { return os.Getenv(EnvRenderer) }
