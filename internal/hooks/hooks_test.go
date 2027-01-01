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

func TestRecallHandsOverTheWholeMemory(t *testing.T) {
	m := newMem(t)
	answer := strings.Repeat("The release script builds six archives and checks each one. ", 9) + "The signing key lives with Dana."
	if _, err := Capture(m, Turn("how does the release script work", answer), "hook:t"); err != nil {
		t.Fatal(err)
	}
	out, err := RecallContext(m, "how does the release script work", 5, DefaultMinScore)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "lives with Dana.") {
		t.Errorf("the end of the memory was cut off: %q", out)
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

func TestNotWorthKeeping(t *testing.T) {
	cases := []struct {
		user, assistant string
		skip            bool
	}{
		// non-answers: they echo the question back above real answers
		{"how big are my balls?", "No idea. Nothing in memory, the wiki, or any tool output says anything about that, and I'm not going to guess.", true},
		{"what's the office wifi?", "**I don't know.** It isn't in the repo or in memory.", true},
		{"where's the backup?", "I’m not sure, nothing I can see says.", true},
		// small talk
		{"yo", "Hey, what do you need? I'm on memport (main, clean as of session start).", true},
		{"thanks", "Anytime. Shout if the deploy acts up again.", true},
		// kept: a short prompt whose reply states something worth having
		{"Yes, connect Claude", "Claude Code is now connected to memport. Things you tell Hermes can come up in Claude Code too.", false},
		{"oops wrong chat", "No worries. Back to the model: it's running on 8081 and the vast.ai tunnel is up.", false},
		// kept: short question, short real answer
		{"web port?", "7417, set with --addr.", false},
		// kept: starts like a non-answer but goes on to do real work
		{"why is the hook slow?", "Not sure at first, so I timed it. " + strings.Repeat("The recall step spends most of its time embedding the prompt. ", 8), false},
		// kept: short prompt, real reply
		{"ok lets improve", strings.Repeat("Starting with ranking: captures now weigh 0.9 against saved notes. ", 4), false},
	}
	for _, c := range cases {
		got := notWorthKeeping(Turn(c.user, c.assistant)) != ""
		if got != c.skip {
			t.Errorf("%q -> skip=%v, want %v", c.user, got, c.skip)
		}
	}
	// text that isn't a turn (a compaction tail) is always kept
	if why := notWorthKeeping("user: no idea\nassistant: no idea"); why != "" {
		t.Errorf("non-turn text skipped: %s", why)
	}
}

func TestCaptureSkipsNonAnswers(t *testing.T) {
	m := newMem(t)
	r, err := Capture(m, Turn("how big is the build server?", "No idea, nothing I can see says."), "hook:t")
	if err != nil {
		t.Fatal(err)
	}
	if r.Stored || r.Skipped != "no answer in reply" {
		t.Fatalf("got %+v", r)
	}
}

func TestContextSummariesAreNotCaptured(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/t.jsonl"
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"fix the door shader"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Fixed: the emission was doubled."}]}}`,
		`{"type":"user","message":{"role":"user","content":"<task-notification> <task-id>b1</task-id> <status>completed</status> </task-notification>"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context. Summary: lots"}}`,
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	user, _, err := LastTurn(path)
	if err != nil || user != "fix the door shader" {
		t.Fatalf("last user turn %q %v", user, err)
	}
	if notWorthKeeping("This session is being continued from a previous conversation that ran out of context. The summary below covers it.") == "" {
		t.Fatal("stored summary text not flagged")
	}
}
