package chatimport

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
)

func read(t *testing.T, name, notesSource string) Export {
	t.Helper()
	e, err := Read(filepath.Join("testdata", name), notesSource)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func noteTexts(e Export) map[string]Note {
	out := map[string]Note{}
	for _, n := range e.Notes {
		out[n.Text] = n
	}
	return out
}

func TestChatGPTFollowsTheShownBranchAndKeepsItsMemory(t *testing.T) {
	e := read(t, "chatgpt_conversations.json", "")
	if len(e.Conversations) != 2 {
		t.Fatalf("conversations = %d, want 2", len(e.Conversations))
	}
	pg := e.Conversations[0]
	if pg.Source != "chatgpt:c-pg" || len(pg.Turns) != 1 {
		t.Fatalf("first conversation = %+v", pg)
	}
	turn := pg.Turns[0]
	if !strings.Contains(turn.User, "Postgres 16") || !strings.HasPrefix(turn.Assistant, "Use pg_dump") {
		t.Errorf("turn = %+v: want the prompt with the final answer on the shown branch", turn)
	}
	if !turn.At.Equal(time.Unix(1714550402, 0)) {
		t.Errorf("turn dated %v", turn.At)
	}
	for _, c := range e.Conversations {
		for _, tr := range c.Turns {
			if strings.Contains(tr.Assistant, "regenerated away") || strings.Contains(tr.Assistant, "print(1)") {
				t.Errorf("imported a dropped branch or a tool call: %q", tr.Assistant)
			}
		}
	}
	if hi := e.Conversations[1]; hi.Source != "chatgpt:c-hi" || hi.Turns[0].User != "yo" {
		t.Errorf("image part not skipped: %+v", hi.Turns)
	}

	notes := noteTexts(e)
	want := map[string]string{
		"User runs Postgres 16 on a Proxmox homelab.":                                          "import:chatgpt-memory",
		"Prefers Go over Python for small tools.":                                              "import:chatgpt-memory",
		"About me (my ChatGPT custom instructions): I run a small homelab on Proxmox.\n\nHow I want answers (my ChatGPT custom instructions): Be blunt, skip the pleasantries.": "import:chatgpt-instructions",
	}
	for text, src := range want {
		n, ok := notes[text]
		if !ok {
			t.Errorf("missing note %q; have %v", text, e.Notes)
			continue
		}
		if n.Source != src {
			t.Errorf("%q from %s, want %s", text, n.Source, src)
		}
	}
	if d := notes["Prefers Go over Python for small tools."].At; d.Format("2006-01-02") != "2024-05-20" {
		t.Errorf("saved memory dated %v, want the date ChatGPT gave it", d)
	}
}

func TestClaudeAIChatsAndMemory(t *testing.T) {
	e := read(t, "claude_conversations.json", "")
	if len(e.Conversations) != 1 || len(e.Conversations[0].Turns) != 2 {
		t.Fatalf("got %+v", e.Conversations)
	}
	c := e.Conversations[0]
	if c.Source != "claude-ai:cl-1" || !strings.HasPrefix(c.Turns[0].Assistant, "Use 2 litre") {
		t.Errorf("turn = %+v: want the text block, not the thinking", c.Turns[0])
	}

	m := read(t, "memories.json", "")
	notes := noteTexts(m)
	for _, want := range []string{
		"Work context: The user is a backend developer who mostly writes Go.",
		"Personal: Lives in Lisbon and grows tomatoes in raised beds.",
		"Personal: Training for a half marathon in October 2025.",
		"The garden project tracks watering schedules in a spreadsheet.",
	} {
		if _, ok := notes[want]; !ok {
			t.Errorf("missing %q; have %q", want, m.Notes)
		}
	}
}

func TestGeminiTakeoutKeepsOnlyPrompts(t *testing.T) {
	e := read(t, "MyActivity.json", "")
	if len(e.Conversations) != 1 || len(e.Conversations[0].Turns) != 1 {
		t.Fatalf("got %+v", e.Conversations)
	}
	tr := e.Conversations[0].Turns[0]
	if e.Conversations[0].Source != "gemini:2025-06-10" || tr.User != "how long should I proof sourdough in a cold fridge" {
		t.Errorf("got %+v", e.Conversations[0])
	}
	if tr.Assistant != "Cold proof it for 12 to 16 hours at 4°C.\n- Shape first\n- Cover it" {
		t.Errorf("reply = %q", tr.Assistant)
	}
}

func TestMemoryListAndTranscript(t *testing.T) {
	e := read(t, "chatgpt_memories.txt", "chatgpt")
	if len(e.Notes) != 3 || e.Notes[0].Source != "import:chatgpt" {
		t.Errorf("notes = %+v (\"ok\" should be dropped)", e.Notes)
	}

	tr := read(t, "abc-session.jsonl", "")
	c := tr.Conversations[0]
	if c.Source != "hook:claude-code:abc-session" || len(c.Turns) != 1 {
		t.Fatalf("got %+v", tr.Conversations)
	}
	if c.Turns[0].Assistant != "Staging API listens on port 8081, set in compose.yml." {
		t.Errorf("want the final message, like the stop hook: %q", c.Turns[0].Assistant)
	}
}

func TestReadsAZipAndAFolder(t *testing.T) {
	dir := t.TempDir()
	zp := filepath.Join(dir, "export.zip")
	f, err := os.Create(zp)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, n := range []string{"claude_conversations.json", "memories.json"} {
		data, err := os.ReadFile(filepath.Join("testdata", n))
		if err != nil {
			t.Fatal(err)
		}
		name := n
		if n == "claude_conversations.json" {
			name = "conversations.json"
		}
		w, _ := zw.Create("export/" + name)
		w.Write(data)
	}
	w, _ := zw.Create("export/users.json")
	w.Write([]byte(`[{"uuid":"a"}]`))
	zw.Close()
	f.Close()

	e, err := Read(zp, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Conversations) != 1 || len(e.Notes) != 4 || len(e.Files) != 2 {
		t.Errorf("zip: %d conversations, %d notes, files %v", len(e.Conversations), len(e.Notes), e.Files)
	}

	all, err := Read("testdata", "")
	if err != nil {
		t.Fatal(err)
	}
	// both conversation files, memories.json, MyActivity.json and the transcript; not the .txt
	if len(all.Files) != 5 {
		t.Errorf("folder read %v", all.Files)
	}
}

func TestItemsFilterScrubAndDate(t *testing.T) {
	key := "ghp_" + strings.Repeat("aB3", 12)
	e := Export{Conversations: []Conversation{{
		Source: "chatgpt:x",
		Turns: []Turn{
			{User: "thanks", Assistant: "Anytime!", At: time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)},
			{User: "my token is " + key + ", why does the deploy fail on staging?", Assistant: "The token lacks the packages scope; add it and redeploy.", At: time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC)},
			{User: "what was the old setting from last year again?", Assistant: "It was 30 seconds before the change in March.", At: time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)},
		},
	}}}
	items, rep := Items(e, time.Date(2023, 6, 1, 0, 0, 0, 0, time.UTC))
	if rep.Turns != 2 || rep.Kept != 1 || rep.Skipped["trivial"]+rep.Skipped["small talk"] != 1 {
		t.Errorf("report %+v", rep)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	if strings.Contains(items[0].Text, key) || !strings.Contains(items[0].Text, "REDACTED") {
		t.Errorf("secret left in: %q", items[0].Text)
	}
	if items[0].Created != float64(time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC).Unix()) || items[0].Source != "chatgpt:x" {
		t.Errorf("item = %+v", items[0])
	}
}

func TestImportSkipsWhatAHookAlreadyCaptured(t *testing.T) {
	m, err := memory.Open(t.TempDir(), memory.Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	e := read(t, "abc-session.jsonl", "")
	turn := e.Conversations[0].Turns[0]
	// the stop hook saw this turn live
	if _, err := hooks.Capture(m, hooks.Turn(turn.User, turn.Assistant), e.Conversations[0].Source); err != nil {
		t.Fatal(err)
	}
	items, _ := Items(e, time.Time{})
	added, skipped, err := Send(m, items, 25, nil)
	if err != nil {
		t.Fatal(err)
	}
	if added != 0 || skipped != 1 {
		t.Errorf("added %d skipped %d: a turn the hook captured was stored twice", added, skipped)
	}

	more := read(t, "chatgpt_conversations.json", "")
	items, rep := Items(more, time.Time{})
	added, _, err = Send(m, items, 2, nil)
	if err != nil || added != rep.Memories {
		t.Fatalf("added %d of %d: %v", added, rep.Memories, err)
	}
	again, _, _ := Send(m, items, 2, nil)
	if again != 0 {
		t.Errorf("importing twice added %d more", again)
	}
	hits, err := m.Vector.Recent(50, "chatgpt:")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hits {
		if h.Created.Year() != 2024 {
			t.Errorf("%q dated %v, want when it was said", h.Text, h.Created)
		}
	}
}

func TestSkipHookedKeepsOnlyTurnsFromBeforeTheHook(t *testing.T) {
	m, err := memory.Open(t.TempDir(), memory.Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	at := func(h int) time.Time { return time.Date(2025, 9, 1, h, 0, 0, 0, time.UTC) }
	src := "hook:claude-code:s1"
	// the hook came on at 11:00 and saved that turn in an older format
	if _, err := m.Import([]memory.ExportMemory{{Text: "User: q2 [older chunk format]", Source: src, Created: float64(at(11).Unix() + 30)}}); err != nil {
		t.Fatal(err)
	}
	e := Export{Conversations: []Conversation{
		{Source: src, Turns: []Turn{{User: "q1", At: at(10)}, {User: "q2", At: at(11)}, {User: "q3", At: at(12)}}},
		{Source: "hook:claude-code:s2", Turns: []Turn{{User: "never hooked", At: at(12)}}},
		{Source: "chatgpt:x", Turns: []Turn{{User: "not a transcript", At: at(12)}}},
	}}
	n, err := SkipHooked(&e, m.Vector)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(e.Conversations[0].Turns) != 1 || e.Conversations[0].Turns[0].User != "q1" {
		t.Errorf("dropped %d, left %+v", n, e.Conversations[0].Turns)
	}
	if len(e.Conversations[1].Turns) != 1 || len(e.Conversations[2].Turns) != 1 {
		t.Errorf("touched sessions the hook never saw: %+v", e.Conversations[1:])
	}
}

func TestOtherFilesAreRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "go.mod")
	os.WriteFile(p, []byte("module x\n\ngo 1.27\n"), 0o644)
	if _, err := Read(p, ""); err == nil {
		t.Error("a go.mod was read as a list of memories")
	}
}
