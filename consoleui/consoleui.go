// SPDX-License-Identifier: MIT
// Copyright (c) 2026 Quardexus

// Package consoleui is the reusable pseudographic module console for Dexus
// hosts. It renders every registered module through the public server facade,
// so embedded hosts do not need access to Dexus internal packages.
package consoleui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/quardexus/dexus/consolekit"
	"github.com/quardexus/dexus/internal/consoletext"
	"github.com/quardexus/dexus/server"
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
}

const (
	// EnvConsole tells native modules that a terminal host is active.
	EnvConsole = consolekit.EnvConsole
	// EnvRenderer lets modules select a pseudographic renderer instead of a
	// browser-oriented or plain-log presentation when they provide one.
	EnvRenderer = consolekit.EnvRenderer
)

// EnableModuleEnvironment marks subsequently started child modules as hosted
// by the shared pseudographic console. Existing modules still have their logs
// and lifecycle rendered by the generic host panels.
func EnableModuleEnvironment() {
	consolekit.EnableEnvironment()
}

type tickMsg time.Time
type actionMsg struct{ err error }
type consoleExitMsg struct{ err error }

type model struct {
	engine    *server.Server
	options   Options
	modules   []server.ModuleInfo
	selected  int
	tab       int
	logOffset int
	follow    bool
	width     int
	height    int
	lastError string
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
		engine: engine, options: options, modules: engine.ListModules(), follow: true,
	}, programOptions...).Run()
	return err
}

func (state model) Init() tea.Cmd { return tick() }

func tick() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(now time.Time) tea.Msg { return tickMsg(now) })
}

func (state model) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch message := message.(type) {
	case tea.WindowSizeMsg:
		state.width, state.height = message.Width, message.Height
	case tickMsg:
		state.modules = state.engine.ListModules()
		if state.selected >= len(state.modules) && state.selected > 0 {
			state.selected = len(state.modules) - 1
		}
		return state, tick()
	case actionMsg:
		if message.err != nil {
			state.lastError = message.err.Error()
		} else {
			state.lastError = ""
		}
		state.modules = state.engine.ListModules()
	case consoleExitMsg:
		if message.err != nil {
			state.lastError = message.err.Error()
		} else {
			state.lastError = ""
		}
		state.modules = state.engine.ListModules()
	case tea.KeyMsg:
		switch message.String() {
		case "q", "ctrl+c":
			state.quitting = true
			return state, tea.Quit
		case "up", "k":
			if state.selected > 0 {
				state.selected--
				state.logOffset = 0
			}
		case "down", "j":
			if state.selected+1 < len(state.modules) {
				state.selected++
				state.logOffset = 0
			}
		case "tab", "right", "l":
			if current, ok := state.current(); ok && moduleInteractive(current) {
				state.tab = (state.tab + 1) % len(tabs)
				state.logOffset = 0
			}
		case "shift+tab", "left", "h":
			if current, ok := state.current(); ok && moduleInteractive(current) {
				state.tab = (state.tab + len(tabs) - 1) % len(tabs)
				state.logOffset = 0
			}
		case "enter":
			if current, ok := state.current(); ok && moduleInteractive(current) {
				process, err := state.engine.ModuleConsole(current.Name)
				if err != nil {
					state.lastError = err.Error()
					break
				}
				return state, tea.Exec(process, func(err error) tea.Msg { return consoleExitMsg{err: err} })
			}
		case "s":
			if current, ok := state.current(); ok {
				return state, func() tea.Msg {
					var err error
					if current.Status == "running" || current.Status == "starting" {
						err = state.engine.StopModule(current.Name)
					} else {
						err = state.engine.StartModule(current.Name)
					}
					return actionMsg{err: err}
				}
			}
		case "a":
			if current, ok := state.current(); ok && moduleInteractive(current) {
				return state, func() tea.Msg {
					return actionMsg{err: state.engine.SetModuleAutostart(current.Name, !current.Autostart)}
				}
			}
		case "f":
			if current, ok := state.current(); ok && moduleInteractive(current) && state.tab == tabLogs {
				state.follow = !state.follow
			}
		case "pgup":
			if current, ok := state.current(); ok && moduleInteractive(current) && state.tab == tabLogs {
				state.follow = false
				state.logOffset += 5
			}
		case "pgdown":
			if current, ok := state.current(); ok && moduleInteractive(current) && state.tab == tabLogs {
				state.logOffset -= 5
				if state.logOffset < 0 {
					state.logOffset = 0
				}
			}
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
	var footer string
	panelHeight := max(4, state.height-2)
	if current, ok := state.current(); ok && moduleInteractive(current) {
		footer = help.Render(" up/down select   enter open CLI   left/right/tab view   s start/stop   a autostart   f follow   q quit")
	} else {
		footer = help.Render(" up/down select   s start/stop   q quit")
	}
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
	return cyan.Render(fmt.Sprintf(" %s%s  —  %d/%d modules running", strings.ToUpper(state.options.Title), version, count, len(state.modules)))
}

func (state model) left(height int) string {
	innerWidth := leftWidth - 4
	lines := make([]string, 0, len(state.modules))
	for index, module := range state.modules {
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
	current, ok := state.current()
	if !ok {
		return box(dim.Render("No modules configured."), width, height)
	}
	if !moduleInteractive(current) {
		return box(state.lifecycle(current, innerWidth, innerHeight), width, height)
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
		body = state.logs(current, innerWidth, bodyHeight)
	case tabDetails:
		body = state.details(current, innerWidth, bodyHeight)
	}
	content := strings.Join(tabParts, "  ") + "\n" + dim.Render(strings.Repeat("─", innerWidth)) + "\n" + body
	return box(content, width, height)
}

func (state model) lifecycle(module server.ModuleInfo, width, height int) string {
	lines := []string{
		row("Name", module.Name),
		row("Status", module.Status),
		"",
		dim.Render("This package does not provide a CLI interface."),
		dim.Render("Only lifecycle start/stop controls are available."),
	}
	if module.LastError != "" {
		lines = append(lines, "", failed.Render(truncate(module.LastError, width)))
	}
	if state.lastError != "" {
		lines = append(lines, "", failed.Render(truncate(state.lastError, width)))
	}
	return fill(lines, height)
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
	if module.LastError != "" {
		lines = append(lines, "", failed.Render(truncate(module.LastError, width)))
	}
	if state.lastError != "" {
		lines = append(lines, "", failed.Render(truncate(state.lastError, width)))
	}
	return fill(lines, height)
}

func (state model) logs(module server.ModuleInfo, width, height int) string {
	entries := state.engine.GetLogs(module.Name)
	start := 0
	if len(entries) > height {
		start = len(entries) - height
		if !state.follow {
			start = max(0, start-state.logOffset)
		}
	}
	lines := make([]string, 0, height)
	for index := start; index < len(entries) && len(lines) < height; index++ {
		lines = append(lines, truncate(entries[index], width))
	}
	if len(lines) == 0 {
		lines = append(lines, dim.Render("No log output yet."))
	}
	if state.follow && len(lines) < height {
		lines = append(lines, running.Render("↓ follow"))
	}
	return fill(lines, height)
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
		for key, item := range module.Parameters {
			lines = append(lines, "  "+key+"="+truncate(fmt.Sprint(item), max(1, width-len(key)-3)))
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

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
