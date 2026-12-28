// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package consolekit

import "testing"

func TestDefaultDeclarationIsValidHostPseudographicContract(t *testing.T) {
	declaration := DefaultDeclaration()
	if err := declaration.Validate(); err != nil {
		t.Fatal(err)
	}
	if declaration.Mode != ModeHost || declaration.Renderer != RendererPseudographic {
		t.Fatalf("unexpected default declaration: %#v", declaration)
	}
}

func TestEnableEnvironment(t *testing.T) {
	t.Setenv(EnvConsole, "")
	t.Setenv(EnvRenderer, "")
	EnableEnvironment()
	if !Active() || Renderer() != RendererPseudographic {
		t.Fatal("console environment was not enabled")
	}
}

func TestNativeDeclarationRequiresExplicitEntrypointArguments(t *testing.T) {
	declaration := Declaration{Schema: SchemaVersion, Mode: ModeNative, Renderer: RendererPseudographic}
	if err := declaration.Validate(); err == nil {
		t.Fatal("native declaration without args was accepted")
	}
	declaration.Args = []string{"--console"}
	if err := declaration.Validate(); err != nil {
		t.Fatal(err)
	}
	if !declaration.Interactive() {
		t.Fatal("valid native declaration is not interactive")
	}
	if DefaultDeclaration().Interactive() {
		t.Fatal("legacy host declaration must remain lifecycle-only")
	}
}
