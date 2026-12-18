package hooks

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplayCountsWhatTheHookInjects(t *testing.T) {
	out := map[string]string{
		"where is staging": recallHeader + "- (2026-12-01, 0.61) Staging moved to Falkenstein.\n- wiki entities/staging (high confidence): Falkenstein",
		"ok":               "",
	}
	rep, err := Replay([]string{"where is staging", "ok"}, func(q string) (string, error) { return out[q], nil })
	if err != nil {
		t.Fatal(err)
	}
	if rep.Prompts != 2 || rep.Memories != 1 || rep.Wiki != 1 || rep.Silent != 1 {
		t.Fatalf("got %+v", rep)
	}
}

func TestReplayKeepsPastedKeysOutOfTheReport(t *testing.T) {
	key := "sk-ant-api03-" + strings.Repeat("a1B2c3D4", 10)
	rep, err := Replay([]string{"here is my key " + key}, func(string) (string, error) { return "", nil })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rep.Results[0].Prompt, key) {
		t.Fatalf("key in report: %q", rep.Results[0].Prompt)
	}
}

func TestCompareReplayFailsOnlyWhenNoiseGrows(t *testing.T) {
	mk := func(counts ...int) ReplayReport {
		var r ReplayReport
		for i, n := range counts {
			r.Results = append(r.Results, ReplayPrompt{Prompt: string(rune('a' + i)), Memories: n})
			r.Memories += n
		}
		return r
	}
	base := mk(3, 3, 3, 3, 3, 3, 0)
	var buf bytes.Buffer
	if CompareReplay(&buf, base, mk(3, 3, 3, 3, 3, 3, 1)) {
		t.Error("one extra line out of 18 is not a regression")
	}
	if !CompareReplay(&buf, base, mk(4, 4, 4, 3, 3, 3, 1)) {
		t.Error("four extra lines out of 18 should fail")
	}
	buf.Reset()
	if CompareReplay(&buf, base, mk(0, 3, 3, 3, 3, 3, 0)) {
		t.Error("fewer lines is not a regression")
	}
	if !strings.Contains(buf.String(), "now get nothing") {
		t.Errorf("a silenced prompt should be listed:\n%s", buf.String())
	}
}

func TestPromptsFromTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "abc-123.jsonl")
	lines := `{"type":"user","message":{"role":"user","content":"where is staging"}}
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Falkenstein."}]}}
{"type":"user","message":{"role":"user","content":"<system-reminder>x</system-reminder>"}}
{"type":"user","message":{"role":"user","content":[{"type":"text","text":"thanks"}]}}
`
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Prompts(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "|") != "where is staging|thanks" {
		t.Fatalf("got %q", got)
	}
	if TranscriptSession(path) != "abc-123" {
		t.Fatalf("session %q", TranscriptSession(path))
	}
}
