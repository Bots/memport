package hooks

import (
	"strings"
	"testing"
	"time"

	"github.com/Bots/memport/internal/memory"
)

func TestLongTurnPiecesKeepTheirQuestion(t *testing.T) {
	m := newMem(t)
	var b strings.Builder
	for i := 0; i < 40; i++ {
		b.WriteString("The staging dashboard listens on port 8443 and sits behind the VPN gateway. ")
	}
	q := "what port does the staging dashboard use"
	if _, err := Capture(m, Turn(q, b.String()), "hook:claude-code:s1"); err != nil {
		t.Fatal(err)
	}
	pieces, _ := m.Recent(50, "hook:claude-code:s1")
	if len(pieces) < 3 {
		t.Fatalf("want several pieces, got %d", len(pieces))
	}
	for _, p := range pieces {
		if !strings.HasPrefix(p.Text, "User: "+q+"\n\nAssistant: ") {
			t.Errorf("piece without its question: %q", p.Text[:60])
		}
		if len(p.Text) > 820 {
			t.Errorf("piece is %d bytes", len(p.Text))
		}
	}
}

// Pieces stored before they carried their question are shown with it.
func TestOldFragmentIsShownWithItsQuestion(t *testing.T) {
	m := newMem(t)
	_, err := m.Vector.AddMany([]string{
		"User: how do I point Hermes at the server\n\nAssistant: Set MEMPORT_REMOTE in the env file.",
		"ngs you tell Hermes about the zebra cluster come up in Claude Code too, via the zebra memport server.",
	}, "hook:claude-code:old", "")
	if err != nil {
		t.Fatal(err)
	}
	out, err := RecallContext(m, "zebra cluster memport server", 5, DefaultMinScore)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "User: how do I point Hermes at the server Assistant: […] you tell Hermes about the zebra") {
		t.Errorf("fragment not shown with its question:\n%s", out)
	}
}

func TestNewerCapturedTurnWinsACloseCall(t *testing.T) {
	m := newRealishMem(t)
	day := float64(24 * time.Hour / time.Second)
	now := float64(time.Now().Unix())
	_, err := m.Import([]memory.ExportMemory{
		{Text: "User: which token do the hooks use\n\nAssistant: The hooks use the full token file.", Source: "hook:claude-code:a", Created: now - 2*day},
		{Text: "User: which token do the hooks use\n\nAssistant: The hooks use the capture token file.", Source: "hook:claude-code:b", Created: now - day},
		{Text: "The hooks use the full token, decided on purpose.", Source: "cli", Created: now - 3*day},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.Recall("which token do the hooks use", 5)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, h := range res.VectorHits {
		order = append(order, h.Source)
	}
	pos := func(src string) int {
		for i, s := range order {
			if s == src {
				return i
			}
		}
		return -1
	}
	if pos("hook:claude-code:b") > pos("hook:claude-code:a") {
		t.Errorf("older turn still ahead of the newer one: %v", order)
	}
	if out, _ := RecallContext(m, "Something went wrong while you were working. Please continue from where you left off.", 5, DefaultMinScore); out != "" {
		t.Errorf("canned prompt recalled: %q", out)
	}
}
