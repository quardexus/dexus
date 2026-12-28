// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

package consoleui

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/quardexus/dexus/server"
)

// screen is the interface of an engine with count web-only modules on a terminal of 100 by 24.
func screen(t *testing.T, count int) (model, *server.Server) {
	t.Helper()
	engine := server.NewWithDefaults(0)
	t.Cleanup(engine.Shutdown)
	for i := range count {
		name := fmt.Sprintf("module-%02d", i)
		if err := engine.RegisterModule(name, "1.0.0", "", "", false, true); err != nil {
			t.Fatal(err)
		}
		if err := engine.SetModuleConfig(name, server.ModuleConfig{Version: "1.0.0", Parameters: map[string]any{"zeta": 1, "alpha": 2, "mid": 3}}); err != nil {
			t.Fatal(err)
		}
	}
	size := terminalSize
	terminalSize = func() (int, int, error) { return 100, 24, nil }
	t.Cleanup(func() { terminalSize = size })
	state := model{engine: engine, options: Options{Title: "Dexus", Log: new(Log)}, errors: map[string]string{}}
	next, _ := state.Update(tickMsg{})
	return next.(model), engine
}

func press(t *testing.T, state model, keys ...string) model {
	t.Helper()
	for _, key := range keys {
		next, command := state.key(key)
		state = next.(model)
		if command != nil {
			next, _ = state.Update(command())
			state = next.(model)
		}
	}
	return state
}

func text(state model) string { return ansi.Strip(state.View()) }

func TestInterfaceFitsTheScreenWithAnyNumberOfModules(t *testing.T) {
	state, _ := screen(t, 40)
	for _, selected := range []int{0, 1, 20, 38, 39} {
		state.open(selected, tabOverview)
		shown := text(state)
		if lines := strings.Count(shown, "\n") + 1; lines != 24 {
			t.Fatalf("module %d: %d lines on a screen of 24", selected, lines)
		}
		if !strings.Contains(shown, "DEXUS") || !strings.Contains(shown, fmt.Sprintf("> module-%02d", selected)) {
			t.Fatalf("module %d: the header or the selection is out of the picture\n%s", selected, shown)
		}
		for _, line := range strings.Split(shown, "\n") {
			if ansi.StringWidth(line) > 100 {
				t.Fatalf("a line is %d wide: %q", ansi.StringWidth(line), line)
			}
		}
	}
	terminalSize = func() (int, int, error) { return 100, 30, nil }
	next, _ := state.Update(tickMsg{})
	if lines := strings.Count(text(next.(model)), "\n") + 1; lines != 30 {
		t.Fatalf("after a resize: %d lines on a screen of 30", lines)
	}
}

// Everything is there for an ordinary module too, not only for one with a CLI.
func TestOrdinaryModuleHasItsViewsAndAutostart(t *testing.T) {
	state, engine := screen(t, 2)
	if shown := text(state); !strings.Contains(shown, "Autostart:    off") || strings.Contains(shown, "open CLI") {
		t.Fatalf("overview:\n%s", shown)
	}
	state = press(t, state, "a")
	if !strings.Contains(text(state), "Autostart:    on") || !engine.ListModules()[0].Autostart {
		t.Fatalf("after a:\n%s", text(state))
	}
	state = press(t, state, "right")
	if !strings.Contains(text(state), "No log output yet.") {
		t.Fatalf("log:\n%s", text(state))
	}
	state = press(t, state, "right")
	details := text(state)
	alpha, mid, zeta := strings.Index(details, "alpha=2"), strings.Index(details, "mid=3"), strings.Index(details, "zeta=1")
	if alpha < 0 || alpha > mid || mid > zeta {
		t.Fatalf("details:\n%s", details)
	}
}

func TestErrorStaysWithItsModule(t *testing.T) {
	state, engine := screen(t, 1)
	missing := filepath.Join(t.TempDir(), "gone")
	if err := engine.RegisterModule("broken", "1.0.0", "./run", missing, false, true); err != nil {
		t.Fatal(err)
	}
	next, _ := state.Update(tickMsg{})
	state = next.(model)
	broken := 0
	for i, module := range state.modules {
		if module.Name == "broken" {
			broken = i
		}
	}
	state.open(broken, tabOverview)
	state = press(t, state, "s")
	if !strings.Contains(text(state), "without its folder") {
		t.Fatalf("the reason is missing:\n%s", text(state))
	}
	state.open(1-broken, tabOverview)
	state = press(t, state, "s")
	if strings.Contains(text(state), "without its folder") {
		t.Fatalf("another module shows it:\n%s", text(state))
	}
	state.open(broken, tabOverview)
	if !strings.Contains(text(state), "without its folder") {
		t.Fatal("the action on another module cleared it")
	}
}

func TestEngineReportsAreShownAndHeld(t *testing.T) {
	state, _ := screen(t, 1)
	report := func(from, to int) {
		for i := from; i < to; i++ {
			fmt.Fprintf(state.options.Log, "[INFO] line %03d\n", i)
		}
	}
	report(0, 100)
	fmt.Fprint(state.options.Log, "[ERROR] Plexus is ")
	if strings.Contains(text(state), "new in the engine log") {
		t.Fatal("half a line counts")
	}
	fmt.Fprint(state.options.Log, "off\n")
	if !strings.Contains(text(state), "1 new in the engine log: e") {
		t.Fatalf("nobody hears about it:\n%s", text(state))
	}
	state = press(t, state, "e")
	if shown := text(state); !strings.Contains(shown, "[ERROR] Plexus is off") || strings.Contains(shown, "new in the engine log") || !strings.Contains(shown, "follow") {
		t.Fatalf("engine log:\n%s", shown)
	}
	state = press(t, state, "pgup")
	held := text(state)
	if strings.Contains(held, "Plexus is off") || !strings.Contains(held, "line 095") || !strings.Contains(held, "held") {
		t.Fatalf("five lines up:\n%s", held)
	}
	report(100, 200)
	if text(state) != held {
		t.Fatal("new lines moved a held log")
	}
	state = press(t, state, "pgdown", "pgdown")
	if !strings.Contains(text(state), "Plexus is off") {
		t.Fatal("the end of the held log is out of reach")
	}
	state = press(t, state, "f")
	if !strings.Contains(text(state), "line 199") {
		t.Fatalf("the log does not follow again:\n%s", text(state))
	}
	for range 200 {
		state = press(t, state, "pgup")
	}
	if !strings.Contains(text(state), "line 000") {
		t.Fatal("the beginning is out of reach")
	}
	state = press(t, state, "e")
	if strings.Contains(text(state), "Engine log") {
		t.Fatal("the engine log does not close")
	}
	report(200, 200+2*maxLogLines)
	if lines, _ := state.options.Log.snapshot(); len(lines) != maxLogLines {
		t.Fatalf("%d lines are kept", len(lines))
	}
}

func TestResultOfAConsoleEndsUpAtItsModule(t *testing.T) {
	state, _ := screen(t, 2)
	next, _ := state.Update(resultMsg{"module-01", errors.New("the console broke")})
	state = next.(model)
	if strings.Contains(text(state), "broke") {
		t.Fatal("shown at another module")
	}
	state = press(t, state, "down")
	if !strings.Contains(text(state), "the console broke") {
		t.Fatalf("not shown:\n%s", text(state))
	}
	if next, command := state.key("q"); command == nil || next.(model).View() != "" {
		t.Fatal("q does not end the interface")
	} else if _, quit := command().(tea.QuitMsg); !quit {
		t.Fatal("q does something else")
	}
}
