package curator

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseDecisionPlainJSON(t *testing.T) {
	d, err := ParseDecision(`{"action": "promote", "merge_into": "", "reasoning": "substantial"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "promote" {
		t.Fatalf("action = %q, want promote", d.Action)
	}
}

func TestParseDecisionWrappedInProseAndFence(t *testing.T) {
	raw := "Sure, here's my decision:\n```json\n{\"action\": \"merge\", \"merge_into\": \"neovim-setup\", \"reasoning\": \"same topic\"}\n```\nhope that helps!"
	d, err := ParseDecision(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if d.Action != "merge" || d.MergeInto != "neovim-setup" {
		t.Fatalf("got %+v", d)
	}
}

func TestParseDecisionMergeRequiresTarget(t *testing.T) {
	_, err := ParseDecision(`{"action": "merge", "merge_into": "", "reasoning": "x"}`)
	if err == nil {
		t.Fatal("expected error for merge with empty merge_into")
	}
}

func TestParseDecisionRejectsUnknownAction(t *testing.T) {
	_, err := ParseDecision(`{"action": "delete_everything", "reasoning": "x"}`)
	if err == nil {
		t.Fatal("expected error for unknown action")
	}
}

func TestParseDecisionNoJSON(t *testing.T) {
	_, err := ParseDecision("I don't know, sorry.")
	if err == nil {
		t.Fatal("expected error when no JSON object present")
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
		json.NewEncoder(w).Encode(generateResponse{Response: `{"action":"discard","merge_into":"","reasoning":"trivial"}`})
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
