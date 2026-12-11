// memport-tui: interactive terminal UI over the same PortableMemory
// used by the CLI and MCP server. Plain scrolling transcript, bare
// `> ` prompt -- no boxes/cards, per the project's established
// terminal style.
package main

import (
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/tui"
)

func main() {
	root := ""
	for i, arg := range os.Args[1:] {
		if arg == "--root" && i+2 <= len(os.Args[1:]) {
			root = os.Args[i+2]
		}
	}
	if root == "" {
		root = os.Getenv("MEMPORT_HOME")
	}
	if root == "" {
		root = "~/.memport"
	}

	mem, err := memory.Open(root, memory.Options{WikiPath: os.Getenv("MEMPORT_WIKI_PATH")})
	if err != nil {
		fmt.Fprintln(os.Stderr, "memport-tui: open memory at", root, ":", err)
		os.Exit(1)
	}
	defer mem.Close()

	p := tea.NewProgram(tui.New(mem), tea.WithAltScreen())
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "memport-tui:", err)
		os.Exit(1)
	}
}
