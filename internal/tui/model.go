// Package tui implements memport's interactive terminal UI: a plain
// scrolling transcript + a bare `> ` prompt, deliberately not a
// boxed/card-based dashboard (see the terminal-ui-design skill's
// default aesthetic). It's a thin REPL over the same
// memory.PortableMemory used by the CLI and MCP server -- no
// separate code path, no behavior drift between interfaces.
package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/Bots/memport/internal/memory"
)

var (
	promptStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true)
	headerStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("13")).Bold(true)
	dimStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	errorStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	successStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
)

type Model struct {
	mem      *memory.PortableMemory
	viewport viewport.Model
	input    textinput.Model
	lines    []string
	ready    bool
	width    int
	height   int
	quitting bool
}

func New(mem *memory.PortableMemory) Model {
	ti := textinput.New()
	ti.Placeholder = "remember <text> | recall <query> | fact set/get | stats | help | quit"
	ti.Focus()
	ti.CharLimit = 2000
	ti.Prompt = ""

	m := Model{
		mem:   mem,
		input: ti,
	}
	m.lines = append(m.lines,
		headerStyle.Render("memport")+dimStyle.Render("  -- portable memory, BYOM (bring your own memory)"),
		dimStyle.Render("root: "+mem.Root),
		dimStyle.Render("type 'help' for commands, 'quit' to exit"),
		"",
	)
	return m
}

func (m Model) Init() tea.Cmd {
	return textinput.Blink
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		inputHeight := 1
		viewportHeight := msg.Height - inputHeight - 1
		if viewportHeight < 1 {
			viewportHeight = 1
		}
		if !m.ready {
			m.viewport = viewport.New(msg.Width, viewportHeight)
			m.ready = true
			m.syncViewport()
		} else {
			m.viewport.Width = msg.Width
			m.viewport.Height = viewportHeight
		}
		m.input.Width = msg.Width - 2

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC:
			m.quitting = true
			return m, tea.Quit
		case tea.KeyEnter:
			line := strings.TrimSpace(m.input.Value())
			if line == "" {
				break
			}
			m.input.SetValue("")
			m.lines = append(m.lines, promptStyle.Render("> ")+line)
			if line == "quit" || line == "exit" || line == "/quit" {
				m.quitting = true
				m.syncViewport()
				return m, tea.Quit
			}
			out := m.execute(line)
			for _, l := range strings.Split(out, "\n") {
				m.lines = append(m.lines, l)
			}
			m.lines = append(m.lines, "")
			m.syncViewport()
			m.viewport.GotoBottom()
		}
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	cmds = append(cmds, cmd)

	if m.ready {
		var vpCmd tea.Cmd
		m.viewport, vpCmd = m.viewport.Update(msg)
		cmds = append(cmds, vpCmd)
	}

	return m, tea.Batch(cmds...)
}

func (m *Model) syncViewport() {
	m.viewport.SetContent(strings.Join(m.lines, "\n"))
}

func (m Model) View() string {
	if m.quitting {
		return ""
	}
	if !m.ready {
		return "initializing..."
	}
	return m.viewport.View() + "\n" + promptStyle.Render("> ") + m.input.View()
}

// execute parses one input line and runs it against the shared
// PortableMemory, returning formatted output for the transcript.
func (m *Model) execute(line string) string {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	cmd := fields[0]
	args := fields[1:]

	switch cmd {
	case "help", "/help":
		return m.helpText()

	case "remember":
		if len(args) == 0 {
			return errorStyle.Render("usage: remember <text>")
		}
		text := strings.Join(args, " ")
		result, err := m.mem.Remember(text, "", "tui")
		if err != nil {
			return errorStyle.Render("error: " + err.Error())
		}
		return formatRemember(result)

	case "recall":
		if len(args) == 0 {
			return errorStyle.Render("usage: recall <query>")
		}
		query := strings.Join(args, " ")
		result, err := m.mem.Recall(query, 5)
		if err != nil {
			return errorStyle.Render("error: " + err.Error())
		}
		return result.AsText()

	case "fact":
		if len(args) < 1 {
			return errorStyle.Render("usage: fact set <entity> <key> <value> | fact get <entity> <key>")
		}
		switch args[0] {
		case "set":
			if len(args) < 4 {
				return errorStyle.Render("usage: fact set <entity> <key> <value>")
			}
			entity, key, value := args[1], args[2], strings.Join(args[3:], " ")
			if err := m.mem.SetFact(entity, key, value, "tui"); err != nil {
				return errorStyle.Render("error: " + err.Error())
			}
			return successStyle.Render(fmt.Sprintf("stored: %s.%s = %s", entity, key, value))
		case "get":
			if len(args) < 3 {
				return errorStyle.Render("usage: fact get <entity> <key>")
			}
			fact, err := m.mem.GetFact(args[1], args[2])
			if err != nil {
				return errorStyle.Render("error: " + err.Error())
			}
			if fact == nil {
				return dimStyle.Render(fmt.Sprintf("no fact found for %s.%s", args[1], args[2]))
			}
			return fmt.Sprintf("%s.%s = %s", fact.Entity, fact.Key, fact.Value)
		default:
			return errorStyle.Render("usage: fact set <entity> <key> <value> | fact get <entity> <key>")
		}

	case "stats":
		stats, err := m.mem.Stats()
		if err != nil {
			return errorStyle.Render("error: " + err.Error())
		}
		return formatStats(stats)

	default:
		return errorStyle.Render(fmt.Sprintf("unknown command %q -- type 'help' for the list", cmd))
	}
}

func (m *Model) helpText() string {
	return strings.Join([]string{
		headerStyle.Render("commands:"),
		"  remember <text>                  store something; the router decides fact vs. vector vs. wiki",
		"  recall <query>                   look up prior memory across all three tiers",
		"  fact set <entity> <key> <value>  set a structured fact directly",
		"  fact get <entity> <key>          look up one structured fact",
		"  stats                            show how much is stored, and the active embedder",
		"  help                             this message",
		"  quit / exit                      leave",
	}, "\n")
}

func formatRemember(r memory.RememberResult) string {
	var b strings.Builder
	if len(r.FactsWritten) > 0 {
		b.WriteString(successStyle.Render("fact(s) stored:") + "\n")
		for _, f := range r.FactsWritten {
			fmt.Fprintf(&b, "  %s\n", f)
		}
	}
	if r.VectorChunks > 0 {
		fmt.Fprintf(&b, successStyle.Render("stored")+" (%d chunk(s) embedded for semantic recall)\n", r.VectorChunks)
	}
	if r.WikiSuggested {
		fmt.Fprintf(&b, dimStyle.Render("flagged for the wiki: %q (review it under ~/.memport/wiki)")+"\n", r.WikiTitleHint)
	}
	if b.Len() == 0 {
		return dimStyle.Render("(nothing stored)")
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatStats(s memory.Stats) string {
	var b strings.Builder
	fmt.Fprintf(&b, headerStyle.Render("root:")+" %s\n", s.Root)
	fmt.Fprintf(&b, headerStyle.Render("embedder:")+" %s\n", s.Embedder)
	fmt.Fprintf(&b, "facts: %d across %d entit%s\n", s.Facts, len(s.Entities), plural(len(s.Entities), "y", "ies"))
	fmt.Fprintf(&b, "vector chunks: %d", s.VectorChunks)
	if s.StaleModelChunks > 0 {
		fmt.Fprintf(&b, dimStyle.Render(" (+%d from a previous embedder, excluded from search until it's active again)"), s.StaleModelChunks)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "wiki pages: %d\n", s.WikiPages)
	return strings.TrimRight(b.String(), "\n")
}

func plural(n int, singular, pluralForm string) string {
	if n == 1 {
		return singular
	}
	return pluralForm
}
