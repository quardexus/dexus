// SPDX-License-Identifier: BSD-3-Clause
// Copyright (c) 2026 Quardexus

// Package consoleui is the reusable pseudographic module console for Dexus
// hosts. It renders every registered module through the public server facade,
// so embedded hosts do not need access to Dexus internal packages.
package consoleui

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/quardexus/dexus/consolekit"
	"github.com/quardexus/dexus/internal/consoletext"
	"github.com/quardexus/dexus/server"
	"golang.org/x/term"
)

const (
	tabOverview = iota
	tabLogs
	tabDetails
	leftWidth = 30
)

var (
	tabs      = []string{"Overview", "Logs", "Details"}
	cyan      = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39"))
	selected  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	dim       = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	running   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("82"))
	failed    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196"))
	value     = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	border    = lipgloss.Color("238")
	help      = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	activeTab = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("39")).Underline(true)
)

type Options struct {
	Title     string
	Version   string
	AltScreen bool
	Context   context.Context
	Log       *Log // what the engine itself reports while the interface owns the screen
}

// EnableModuleEnvironment marks subsequently started child modules as hosted
// by the shared pseudographic console. Existing modules still have their logs
// and lifecycle rendered by the generic host panels.
func EnableModuleEnvironment() {
	consolekit.EnableEnvironment()
}

type tickMsg time.Time

// resultMsg is the end of an action on one module, or of its own console.
type resultMsg struct {
	module string
	err    error
}

type model struct {
	engine    *server.Server
	options   Options
	modules   []server.ModuleInfo
	selected  int
	tab       int
	held      []string // the log as it was when it was stopped; nil follows it
	logOffset int      // lines above the end of held
	engineLog bool     // the engine's own log instead of a module
	seen      int      // warnings of the engine that were looked at
	width     int
	height    int
	errors    map[string]string // the last failed action of each module
	quitting  bool
}

// Run owns the current terminal until the user presses q or Ctrl+C.
func Run(engine *server.Server, options Options) error {
	if engine == nil {
		return fmt.Errorf("consoleui: nil Dexus server")
	}
	if options.Title == "" {
		options.Title = "DEXUS"
	}
	EnableModuleEnvironment()
	engine.SetConsoleMode(true)
	defer engine.SetConsoleMode(false)
	programOptions := []tea.ProgramOption{}
	if options.AltScreen {
		programOptions = append(programOptions, tea.WithAltScreen())
	}
	if options.Context != nil {
		programOptions = append(programOptions, tea.WithContext(options.Context))
	}
	_, err := tea.NewProgram(model{
		engine: engine, options: options, modules: engine.ListModules(), errors: map[string]string{},
	}, programOptions...).Run()
	return err
}

func (state model) Init() tea.Cmd { return tick() }

func tick() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(now time.Time) tea.Msg { return tickMsg(now) })
}

// terminalSize is replaced by tests.
var terminalSize = func() (int, int, error) { return term.GetSize(int(os.Stdout.Fd())) }

func (state model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		state.width, state.height = message.Width, message.Height
	case tickMsg:
		// Windows reports a new size only together with the next key.
		if width, height, err := terminalSize(); err == nil && width > 0 && height > 0 {
			state.width, state.height = width, height
		}
		state.refresh()
		return state, tick()
	case resultMsg:
		delete(state.errors, message.module)
		if message.err != nil {
			state.errors[message.module] = message.err.Error()
		}
		state.refresh()
	case tea.KeyMsg:
		return state.key(message.String())
	}
	return state, nil
}

func (state *model) refresh() {
	name := ""
	if current, ok := state.current(); ok {
		name = current.Name
	}
	state.modules = state.engine.ListModules()
	// A module that was added or removed does not move the selection.
	if at := slices.IndexFunc(state.modules, func(module server.ModuleInfo) bool { return module.Name == name }); at >= 0 {
		state.selected = at
	}
	state.selected = max(0, min(state.selected, len(state.modules)-1))
	if state.engineLog && state.options.Log != nil {
		_, state.seen = state.options.Log.snapshot()
	}
}

// open shows another module or tab from its newest line on.
func (state *model) open(selected, tab int) {
	state.selected, state.tab, state.engineLog = selected, tab, false
	state.held, state.logOffset = nil, 0
}

func (state model) key(name string) (tea.Model, tea.Cmd) {
	current, found := state.current()
	switch name {
	case "q", "ctrl+c":
		state.quitting = true
		return state, tea.Quit
	case "e":
		if state.options.Log != nil {
			state.engineLog = !state.engineLog
			state.held, state.logOffset = nil, 0
			_, state.seen = state.options.Log.snapshot()
		}
	case "f":
		if state.held == nil {
			state.held = state.shownLog()
		} else {
			state.held, state.logOffset = nil, 0
		}
	case "pgup":
		if state.held == nil {
			state.held = state.shownLog()
		}
		state.logOffset = min(state.logOffset+5, max(0, len(state.held)-1))
	case "pgdown":
		state.logOffset = max(0, state.logOffset-5)
	}
	if !found {
		return state, nil
	}
	switch name {
	case "up", "k":
		state.open(max(0, state.selected-1), state.tab)
	case "down", "j":
		state.open(min(len(state.modules)-1, state.selected+1), state.tab)
	case "tab", "right", "l":
		state.open(state.selected, (state.tab+1)%len(tabs))
	case "shift+tab", "left", "h":
		state.open(state.selected, (state.tab+len(tabs)-1)%len(tabs))
	case "enter":
		if !moduleInteractive(current) {
			break
		}
		process, err := state.engine.ModuleConsole(current.Name)
		if err != nil {
			state.errors[current.Name] = err.Error()
			break
		}
		return state, tea.Exec(process, func(err error) tea.Msg { return resultMsg{current.Name, err} })
	case "s":
		return state, func() tea.Msg {
			if current.Status == "running" || current.Status == "starting" {
				return resultMsg{current.Name, state.engine.StopModule(current.Name)}
			}
			return resultMsg{current.Name, state.engine.StartModule(current.Name)}
		}
	case "a":
		return state, func() tea.Msg {
			return resultMsg{current.Name, state.engine.SetModuleAutostart(current.Name, !current.Autostart)}
		}
	}
	return state, nil
}

func (state model) current() (server.ModuleInfo, bool) {
	if state.selected < 0 || state.selected >= len(state.modules) {
		return server.ModuleInfo{}, false
	}
	return state.modules[state.selected], true
}

func (state model) View() string {
	if state.quitting {
		return ""
	}
	if state.width == 0 || state.height == 0 {
		return "Initializing console..."
	}
	header := state.header()
	panelHeight := max(4, state.height-2)
	keys := " up/down select   left/right view   s start/stop   a autostart   f hold log"
	if current, ok := state.current(); ok && moduleInteractive(current) {
		keys += "   enter open CLI"
	}
	if state.options.Log != nil {
		keys += "   e engine log"
	}
	footer := help.Render(truncate(keys+"   q quit", state.width))
	left := state.left(panelHeight)
	right := state.right(panelHeight)
	return lipgloss.JoinVertical(lipgloss.Left, header, lipgloss.JoinHorizontal(lipgloss.Top, left, right), footer)
}

func (state model) header() string {
	count := 0
	for _, module := range state.modules {
		if module.Status == "running" {
			count++
		}
	}
	version := ""
	if state.options.Version != "" {
		version = " " + state.options.Version
	}
	header := cyan.Render(fmt.Sprintf(" %s%s  —  %d/%d modules running", strings.ToUpper(state.options.Title), version, count, len(state.modules)))
	if state.options.Log != nil {
		if _, warnings := state.options.Log.snapshot(); warnings > state.seen {
			header += failed.Render(fmt.Sprintf("   %d new in the engine log: e", warnings-state.seen))
		}
	}
	return header
}

func (state model) left(height int) string {
	innerWidth := leftWidth - 4
	// Only what fits, with the selected module in view.
	room := max(1, height-2)
	first := max(0, min(state.selected-room/2, len(state.modules)-room))
	last := min(len(state.modules), first+room)
	lines := make([]string, 0, last-first)
	for index := first; index < last; index++ {
		module := state.modules[index]
		marker := "  "
		style := dim
		if index == state.selected {
			marker, style = "> ", selected
		}
		status := "STP"
		statusStyle := dim
		switch module.Status {
		case "running":
			status, statusStyle = "RUN", running
		case "starting":
			status, statusStyle = "...", running
		case "error":
			status, statusStyle = "ERR", failed
		}
		cli := "   "
		if moduleInteractive(module) {
			cli = cyan.Render("CLI")
		}
		nameWidth := max(1, innerWidth-10)
		lines = append(lines, style.Render(marker+pad(truncate(module.Name, nameWidth), nameWidth))+" "+cli+" "+statusStyle.Render(status))
	}
	if len(lines) == 0 {
		lines = append(lines, dim.Render("No modules"))
	}
	return box(strings.Join(lines, "\n"), leftWidth, height)
}

func (state model) right(height int) string {
	width := max(24, state.width-leftWidth)
	innerWidth := max(1, width-4)
	innerHeight := max(1, height-4)
	if state.engineLog {
		title := activeTab.Render("Engine log") + "\n" + dim.Render(strings.Repeat("─", innerWidth)) + "\n"
		return box(title+state.logs(innerWidth, max(1, innerHeight-2)), width, height)
	}
	current, ok := state.current()
	if !ok {
		return box(dim.Render("No modules configured."), width, height)
	}
	tabParts := make([]string, len(tabs))
	for index, name := range tabs {
		if index == state.tab {
			tabParts[index] = activeTab.Render(name)
		} else {
			tabParts[index] = dim.Render(name)
		}
	}
	bodyHeight := max(1, innerHeight-2)
	body := ""
	switch state.tab {
	case tabOverview:
		body = state.overview(current, innerWidth, bodyHeight)
	case tabLogs:
		body = state.logs(innerWidth, bodyHeight)
	case tabDetails:
		body = state.details(current, innerWidth, bodyHeight)
	}
	content := strings.Join(tabParts, "  ") + "\n" + dim.Render(strings.Repeat("─", innerWidth)) + "\n" + body
	return box(content, width, height)
}

func moduleInteractive(module server.ModuleInfo) bool {
	return module.Console != nil && module.Console.Interactive()
}

func (state model) overview(module server.ModuleInfo, width, height int) string {
	lines := []string{
		row("Name", module.Name),
		row("Status", module.Status),
		row("Autostart", onOff(module.Autostart)),
	}
	if module.Port > 0 {
		lines = append(lines, row("Port", fmt.Sprint(module.Port)))
	}
	if module.PID > 0 {
		lines = append(lines, row("PID", fmt.Sprint(module.PID)))
	}
	if module.StartTime != nil {
		lines = append(lines, row("Uptime", formatDuration(time.Since(*module.StartTime))))
	}
	if !moduleInteractive(module) {
		lines = append(lines, row("CLI", "none"))
	}
	for _, problem := range []string{module.LastError, state.errors[module.Name]} {
		if problem != "" {
			lines = append(lines, "", failed.Render(truncate(problem, width)))
		}
	}
	return fill(lines, height)
}

// shownLog is the log of the right panel as it is now.
func (state model) shownLog() []string {
	if state.engineLog {
		entries, _ := state.options.Log.snapshot()
		return entries
	}
	current, _ := state.current()
	return append([]string{}, state.engine.GetLogs(current.Name)...)
}

func (state model) logs(width, height int) string {
	entries, mark := state.held, dim.Render(truncate("— held, f follows —", width))
	if state.held == nil {
		entries, mark = state.shownLog(), running.Render(truncate("↓ follow", width))
	}
	if len(entries) == 0 {
		return fill([]string{dim.Render("No log output yet."), mark}, height)
	}
	room := max(1, height-1)
	end := max(min(room, len(entries)), len(entries)-state.logOffset)
	lines := make([]string, 0, height)
	for _, entry := range entries[max(0, end-room):end] {
		lines = append(lines, truncate(entry, width))
	}
	return fill(append(lines, mark), height)
}

func (state model) details(module server.ModuleInfo, width, height int) string {
	lines := []string{
		row("Command", truncate(module.Command, max(1, width-15))),
		row("Workdir", truncate(module.WorkDir, max(1, width-15))),
		row("Frontend", onOff(module.Frontend)),
	}
	if len(module.Args) > 0 {
		lines = append(lines, row("Arguments", truncate(strings.Join(module.Args, " "), max(1, width-15))))
	}
	if len(module.Parameters) > 0 {
		lines = append(lines, "", dim.Render("Parameters:"))
		for _, key := range slices.Sorted(maps.Keys(module.Parameters)) {
			lines = append(lines, truncate("  "+key+"="+fmt.Sprint(module.Parameters[key]), width))
		}
	}
	return fill(lines, height)
}

func box(content string, width, height int) string {
	return lipgloss.NewStyle().Width(max(1, width-2)).Height(max(1, height-2)).
		Border(lipgloss.RoundedBorder()).BorderForeground(border).Padding(0, 1).Render(content)
}

func row(label, text string) string { return dim.Render(pad(label+":", 13)) + " " + value.Render(text) }

func fill(lines []string, height int) string {
	for len(lines) < height {
		lines = append(lines, "")
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	return strings.Join(lines, "\n")
}

func truncate(text string, limit int) string {
	return consoletext.Line(text, limit)
}

func pad(text string, width int) string {
	length := len([]rune(text))
	if length >= width {
		return text
	}
	return text + strings.Repeat(" ", width-length)
}

func formatDuration(duration time.Duration) string {
	return fmt.Sprintf("%02d:%02d:%02d", int(duration.Hours()), int(duration.Minutes())%60, int(duration.Seconds())%60)
}

func onOff(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}
