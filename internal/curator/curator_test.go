package curator

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseDecisionLineFormat(t *testing.T) {
	d, err := ParseDecision("ACTION: promote\nMERGE_INTO:\nREASONING: substantial and standalone")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "promote" {
		t.Fatalf("action = %q, want promote", d.Action)
	}
	if d.Reasoning != "substantial and standalone" {
		t.Fatalf("reasoning = %q", d.Reasoning)
	}
}

func TestParseDecisionLineFormatWithUnescapedQuotesInReasoning(t *testing.T) {
	// This exact shape (a quoted phrase inside the reasoning text)
	// broke the old pure-JSON parser live: the model's own quotes
	// around "needs review" made the JSON invalid. Labeled lines
	// have nothing to escape, so this must just work.
	raw := "ACTION: promote\n" +
		"MERGE_INTO:\n" +
		`REASONING: the "needs review" tag exists but this note could have been improved and clearly explained`
	d, err := ParseDecision(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "promote" {
		t.Fatalf("action = %q, want promote", d.Action)
	}
	if !strings.Contains(d.Reasoning, `"needs review"`) {
		t.Fatalf("reasoning should preserve the quoted phrase verbatim, got: %q", d.Reasoning)
	}
}

func TestParseDecisionLineFormatCaseInsensitiveAndWhitespaceTolerant(t *testing.T) {
	d, err := ParseDecision("  action:  MERGE  \n  merge_into:   neovim-setup  \n  reasoning:   same topic  ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "merge" || d.MergeInto != "neovim-setup" || d.Reasoning != "same topic" {
		t.Fatalf("got %+v", d)
	}
}

func TestParseDecisionLineFormatMultilineReasoning(t *testing.T) {
	raw := "ACTION: discard\nMERGE_INTO:\nREASONING: this is trivial.\nIt's just a passing comment,\nnot worth keeping."
	d, err := ParseDecision(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "discard" {
		t.Fatalf("action = %q", d.Action)
	}
	if !strings.Contains(d.Reasoning, "trivial") || !strings.Contains(d.Reasoning, "not worth keeping") {
		t.Fatalf("expected rambled reasoning to be folded together, got: %q", d.Reasoning)
	}
}

func TestParseDecisionLineFormatMergeRequiresTarget(t *testing.T) {
	_, err := ParseDecision("ACTION: merge\nMERGE_INTO:\nREASONING: duplicate")
	if err == nil {
		t.Fatal("expected error for merge with empty merge_into")
	}
}

func TestParseDecisionLineFormatRejectsUnknownAction(t *testing.T) {
	_, err := ParseDecision("ACTION: delete_everything\nREASONING: x")
	if err == nil {
		t.Fatal("expected error for unknown action")
	}
}

// These three are the exact shapes a real locally-pulled llama3.2:1b
// produced live, despite explicit instructions to use "ACTION: ..."
// -- small models reliably drop the label. Caught by actually testing
// against the real model, not just a hand-written mock.
func TestParseDecisionLineFormatBareActionWithColonAndInlineReasoning(t *testing.T) {
	raw := "promote: \nMERGE_INTO: \nREASONING: This note is a standalone discussion of the low confidence placeholder, providing context and reasoning behind it."
	d, err := ParseDecision(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "promote" {
		t.Fatalf("action = %q, want promote", d.Action)
	}
}

func TestParseDecisionLineFormatBareActionNoColonNoLabel(t *testing.T) {
	raw := "keep\nMERGE_INTO: draft-note\nREASONING: This note is unclear and attempts to reproduce a bug that should not be considered verified."
	d, err := ParseDecision(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "keep" {
		t.Fatalf("action = %q, want keep", d.Action)
	}
	if d.MergeInto != "draft-note" {
		t.Fatalf("merge_into = %q", d.MergeInto)
	}
}

func TestParseDecisionLineFormatBareActionWithInlineSentenceBeforeLabels(t *testing.T) {
	raw := "promote: The low confidence placeholder is the smartest part of this design.\nMERGE_INTO: placeholder\nREASONING: It is not clear what this note is trying to verify or check."
	d, err := ParseDecision(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "promote" {
		t.Fatalf("action = %q, want promote", d.Action)
	}
	if d.MergeInto != "placeholder" {
		t.Fatalf("merge_into = %q", d.MergeInto)
	}
}

// Some models ignore the format instructions entirely and free-lance
// JSON anyway -- the fallback path should still handle that.
func TestParseDecisionFallsBackToJSONWhenNoLabeledLines(t *testing.T) {
	raw := "Sure, here's my decision:\n```json\n{\"action\": \"merge\", \"merge_into\": \"neovim-setup\", \"reasoning\": \"same topic\"}\n```\nhope that helps!"
	d, err := ParseDecision(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "merge" || d.MergeInto != "neovim-setup" {
		t.Fatalf("got %+v", d)
	}
}

func TestParseDecisionJSONFallbackMergeRequiresTarget(t *testing.T) {
	_, err := ParseDecision(`{"action": "merge", "merge_into": "", "reasoning": "x"}`)
	if err == nil {
		t.Fatal("expected error for merge with empty merge_into")
	}
}

func TestParseDecisionJSONFallbackRejectsUnknownAction(t *testing.T) {
	_, err := ParseDecision(`{"action": "delete_everything", "reasoning": "x"}`)
	if err == nil {
		t.Fatal("expected error for unknown action")
	}
}

func TestParseDecisionNoParseableContent(t *testing.T) {
	_, err := ParseDecision("I don't know, sorry.")
	if err == nil {
		t.Fatal("expected error when nothing parseable is present")
	}
}

func TestBuildPromptIncludesRelatedPages(t *testing.T) {
	p := BuildPrompt("Neovim setup notes", "Using gopls with neovim for Go.", []RelatedPage{
		{Slug: "neovim-setup", Title: "Neovim setup", Excerpt: "Existing neovim config notes"},
	})
	if !strings.Contains(p, "neovim-setup") {
		t.Fatalf("prompt missing related page slug: %s", p)
	}
	if !strings.Contains(p, "Neovim setup notes") {
		t.Fatalf("prompt missing draft title: %s", p)
	}
	if strings.Contains(p, "{") {
		t.Fatalf("prompt should no longer ask for JSON: %s", p)
	}
}

func TestBuildPromptNoRelatedPages(t *testing.T) {
	p := BuildPrompt("Something new", "body text", nil)
	if !strings.Contains(p, "none found") {
		t.Fatalf("expected 'none found' marker, got: %s", p)
	}
}

func TestChatClientCompleteAgainstFakeOllama(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/generate" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		var req generateRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if req.Model != "test-model" {
			t.Fatalf("model = %q", req.Model)
		}
		json.NewEncoder(w).Encode(generateResponse{Response: "ACTION: discard\nMERGE_INTO:\nREASONING: trivial"})
	}))
	defer srv.Close()

	client := NewChatClient(srv.URL, "test-model")
	out, err := client.Complete("review this")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	d, err := ParseDecision(out)
	if err != nil {
		t.Fatalf("ParseDecision: %v", err)
	}
	if d.Action != "discard" {
		t.Fatalf("action = %q, want discard", d.Action)
	}
}

func TestChatClientCompleteModelNotPulled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := NewChatClient(srv.URL, "missing-model")
	_, err := client.Complete("review this")
	if err == nil {
		t.Fatal("expected error for 404 response")
	}
	if !strings.Contains(err.Error(), "ollama pull missing-model") {
		t.Fatalf("error should point at the fix, got: %v", err)
	}
}
