package hooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/memory"
)

func newMem(t *testing.T) *memory.PortableMemory {
	t.Helper()
	m, err := memory.Open(t.TempDir(), memory.Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

const transcript = `{"type":"summary","summary":"x"}
{"type":"user","message":{"role":"user","content":"first question"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"first answer"}]}}
{"type":"user","isMeta":true,"message":{"role":"user","content":"<system-reminder>meta</system-reminder>"}}
{"type":"user","message":{"role":"user","content":"<command-name>/hooks</command-name>"}}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"the CI test on the api repo keeps flaking, why?"}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Let me look."},{"type":"tool_use","id":"t1","name":"Read","input":{}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"file body"}]}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Probably a race in the cache warmup step."}]}}
not json at all
`

func writeTranscript(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLastTurn(t *testing.T) {
	user, assistant, err := LastTurn(writeTranscript(t))
	if err != nil {
		t.Fatal(err)
	}
	if user != "the CI test on the api repo keeps flaking, why?" {
		t.Errorf("user = %q", user)
	}
	if assistant != "Let me look.\n\nProbably a race in the cache warmup step." {
		t.Errorf("assistant = %q", assistant)
	}
}

func TestTail(t *testing.T) {
	tail, err := Tail(writeTranscript(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	want := "assistant: Let me look.\nassistant: Probably a race in the cache warmup step."
	if tail != want {
		t.Errorf("tail = %q", tail)
	}
}

func TestCaptureRespectsPauseAndSkipsTrivia(t *testing.T) {
	m := newMem(t)
	turn := Turn("the CI test on the api repo keeps flaking", "Probably a race in the cache warmup step.")

	if r, _ := Capture(m, Turn("ok", "thanks"), "hook:t"); r.Stored || r.Skipped != "trivial" {
		t.Errorf("trivial turn: %+v", r)
	}
	_ = m.SetCapturePaused(true)
	if r, _ := Capture(m, turn, "hook:t"); r.Stored || r.Skipped != "capture paused" {
		t.Errorf("paused: %+v", r)
	}
	_ = m.SetCapturePaused(false)
	if r, err := Capture(m, turn, "hook:t"); err != nil || !r.Stored {
		t.Fatalf("capture: %+v %v", r, err)
	}
	if r, _ := Capture(m, turn+" token ghp_"+strings.Repeat("aB3", 12), "hook:t"); len(r.Redacted) == 0 {
		t.Errorf("secret not reported as redacted: %+v", r)
	}
	recent, _ := m.Recent(10, "hook:")
	if len(recent) != 2 {
		t.Fatalf("recent = %d, want 2", len(recent))
	}
}

func TestRecallContext(t *testing.T) {
	m := newMem(t)
	if out, err := RecallContext(m, "anything about the api repo", 5, DefaultMinScore); err != nil || out != "" {
		t.Fatalf("empty memory should give no context, got %q %v", out, err)
	}
	if _, err := Capture(m, Turn("the CI test on the api repo keeps flaking", "Probably a race in the cache warmup step."), "hook:t"); err != nil {
		t.Fatal(err)
	}
	out, err := RecallContext(m, "why is the api repo CI test flaking", 5, DefaultMinScore)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Relevant memories from memport") || !strings.Contains(out, "cache warmup") {
		t.Errorf("context = %q", out)
	}
	if out, _ := RecallContext(m, "banana bread recipe", 5, DefaultMinScore); out != "" {
		t.Errorf("unrelated query injected context: %q", out)
	}
}

func hookCommands(t *testing.T, settings []byte, event string) []string {
	t.Helper()
	var s struct {
		Hooks map[string][]struct {
			Hooks []hookCmd `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(settings, &s); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, settings)
	}
	var out []string
	for _, g := range s.Hooks[event] {
		for _, h := range g.Hooks {
			out = append(out, h.Command)
		}
	}
	return out
}

func TestUpdateClaudeSettings(t *testing.T) {
	existing := []byte(`{
  "model": "opus",
  "hooks": {
    "Stop": [{"matcher": "", "hooks": [{"type": "command", "command": "notify-send done"}]}],
    "PostToolUse": [{"matcher": "Edit", "hooks": [{"type": "command", "command": "gofmt -w"}]}]
  },
  "permissions": {"allow": ["Bash(ls)"]}
}`)
	bin := "/opt/my tools/memport"

	once, err := UpdateClaudeSettings(existing, bin, Target{}, true)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := UpdateClaudeSettings(once, bin, Target{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if string(once) != string(twice) {
		t.Errorf("install is not idempotent:\n%s\n---\n%s", once, twice)
	}
	stop := hookCommands(t, once, "Stop")
	if len(stop) != 2 || stop[0] != "notify-send done" || stop[1] != `'/opt/my tools/memport' hook claude-code stop` {
		t.Errorf("Stop hooks = %q", stop)
	}
	if p := hookCommands(t, once, "UserPromptSubmit"); len(p) != 1 || !strings.HasSuffix(p[0], "hook claude-code prompt") {
		t.Errorf("UserPromptSubmit = %q", p)
	}
	s := string(once)
	if strings.Index(s, `"model"`) > strings.Index(s, `"hooks"`) || strings.Index(s, `"hooks"`) > strings.Index(s, `"permissions"`) {
		t.Errorf("top-level key order changed:\n%s", s)
	}

	removed, err := UpdateClaudeSettings(once, bin, Target{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(removed), "memport") {
		t.Errorf("uninstall left memport entries:\n%s", removed)
	}
	if stop := hookCommands(t, removed, "Stop"); len(stop) != 1 || stop[0] != "notify-send done" {
		t.Errorf("uninstall touched other hooks: %q", stop)
	}
	if !strings.Contains(string(removed), "gofmt -w") || !strings.Contains(string(removed), "Bash(ls)") {
		t.Errorf("uninstall lost other settings:\n%s", removed)
	}

	fresh, err := UpdateClaudeSettings(nil, "/usr/bin/memport", Target{Root: "/data/mem"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if p := hookCommands(t, fresh, "PreCompact"); len(p) != 1 || p[0] != "/usr/bin/memport hook claude-code pre-compact --root /data/mem" {
		t.Errorf("fresh PreCompact = %q", p)
	}
	empty, _ := UpdateClaudeSettings(fresh, "/usr/bin/memport", Target{}, false)
	if strings.TrimSpace(string(empty)) != "{}" {
		t.Errorf("uninstall from fresh = %q", empty)
	}
}

func TestKeepEndsKeepsQuestionAndConclusion(t *testing.T) {
	text := "User: why is staging slow?\n\nAssistant: " + strings.Repeat("investigating é ", 600) + "Conclusion: the cache was off."
	got := keepEnds(text, MaxCaptureChars)
	if len(got) > MaxCaptureChars || !utf8.ValidString(got) {
		t.Fatalf("len %d, valid %v", len(got), utf8.ValidString(got))
	}
	if !strings.HasPrefix(got, "User: why is staging slow?") || !strings.HasSuffix(got, "Conclusion: the cache was off.") || !strings.Contains(got, "[…]") {
		t.Fatalf("ends lost: %q … %q", got[:40], got[len(got)-40:])
	}
	if keepEnds("short", 100) != "short" {
		t.Fatal("short text changed")
	}
}
