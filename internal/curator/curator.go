// Package curator runs a second-pass review over wiki pages the
// router auto-filed as "wiki-worthy" on first write: for each one it
// asks a local Ollama chat model whether the draft should be
// promoted (kept as its own page, confidence raised a notch),
// merged into a related existing page, discarded as trivial, or left
// flagged because the model itself isn't sure.
//
// This is explicitly NOT the same thing as a human confirming a
// page -- an agent reviewing its own prior output is a second
// opinion, not ground truth. Confidence only reaches "high" through
// memory.PortableMemory.Confirm, a deliberately separate, human-only
// path. See the "known weak spot" this closes: before this package
// existed, "needs review" was a label nothing ever acted on.
package curator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const defaultOllamaURL = "http://localhost:11434"

// ChatClient talks to Ollama's /api/generate. Deliberately not the
// embeddings.Embedder interface -- this needs free-form reasoning
// text back, not a vector.
type ChatClient struct {
	baseURL string
	model   string
	client  *http.Client
}

func NewChatClient(baseURL, model string) *ChatClient {
	if baseURL == "" {
		baseURL = defaultOllamaURL
	}
	return &ChatClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		model:   model,
		client:  &http.Client{Timeout: 60 * time.Second},
	}
}

type generateRequest struct {
	Model  string `json:"model"`
	Prompt string `json:"prompt"`
	Stream bool   `json:"stream"`
}

type generateResponse struct {
	Response string `json:"response"`
}

// Complete sends prompt to Ollama and returns its raw text response.
// Errors are written to point at the fix ("is it pulled?", "is it
// running?") rather than just surfacing the HTTP failure, matching
// the embeddings package's convention for the same kind of error.
func (c *ChatClient) Complete(prompt string) (string, error) {
	body, err := json.Marshal(generateRequest{Model: c.model, Prompt: prompt, Stream: false})
	if err != nil {
		return "", err
	}
	resp, err := c.client.Post(c.baseURL+"/api/generate", "application/json", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("curator: ollama request: %w (is ollama running? try: ollama serve)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("curator: ollama status %d (is %q pulled? try: ollama pull %s)", resp.StatusCode, c.model, c.model)
	}
	var out generateResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("curator: decode: %w", err)
	}
	return out.Response, nil
}

// Decision is the model's verdict on one draft page.
type Decision struct {
	Action    string `json:"action"`     // "promote" | "merge" | "discard" | "keep"
	MergeInto string `json:"merge_into"` // slug, only meaningful for "merge"
	Reasoning string `json:"reasoning"`
}

var jsonBlockRe = regexp.MustCompile(`(?s)\{.*\}`)

// ParseDecision extracts the first {...} object from a model's
// response and decodes it. Models reliably wrap JSON in prose or
// code fences even when told not to, so this is lenient about what
// surrounds the object and strict about what's inside it.
func ParseDecision(raw string) (Decision, error) {
	m := jsonBlockRe.FindString(raw)
	if m == "" {
		return Decision{}, fmt.Errorf("curator: no JSON object in model output: %q", truncate(raw, 200))
	}
	var d Decision
	if err := json.Unmarshal([]byte(m), &d); err != nil {
		return Decision{}, fmt.Errorf("curator: invalid decision JSON: %w (raw: %q)", err, truncate(m, 200))
	}
	switch d.Action {
	case "promote", "merge", "discard", "keep":
	default:
		return Decision{}, fmt.Errorf("curator: unknown action %q", d.Action)
	}
	if d.Action == "merge" && strings.TrimSpace(d.MergeInto) == "" {
		return Decision{}, fmt.Errorf("curator: action \"merge\" with empty merge_into")
	}
	return d, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// RelatedPage is one existing wiki page offered as context so the
// model can actually spot a duplicate instead of guessing blind.
type RelatedPage struct {
	Slug    string
	Title   string
	Excerpt string
}

// BuildPrompt renders the draft + related-page context into the
// review prompt. Plain function, not a method, so it's unit-testable
// without a running Ollama -- the prompt text is the one part of
// this package worth pinning down with a test.
func BuildPrompt(draftTitle, draftBody string, related []RelatedPage) string {
	var b strings.Builder
	b.WriteString("You are reviewing one auto-filed wiki note before it gets trusted.\n")
	b.WriteString("Respond with ONLY a JSON object, no prose, no code fence:\n")
	b.WriteString(`{"action": "promote|merge|discard|keep", "merge_into": "slug-or-empty-string", "reasoning": "one short sentence"}` + "\n\n")
	b.WriteString("promote: a real, standalone, substantial note worth keeping as its own page.\n")
	b.WriteString("merge: duplicates or extends one of the related pages below -- fold it in instead of keeping two pages on the same thing. Set merge_into to that page's slug.\n")
	b.WriteString("discard: trivial, a passing mention, or not actually useful as a standing note.\n")
	b.WriteString("keep: genuinely unclear -- leave it flagged for a human instead of guessing.\n\n")
	fmt.Fprintf(&b, "DRAFT NOTE\ntitle: %s\n%s\n\n", draftTitle, draftBody)
	if len(related) == 0 {
		b.WriteString("RELATED EXISTING PAGES: none found.\n")
	} else {
		b.WriteString("RELATED EXISTING PAGES:\n")
		for _, r := range related {
			fmt.Fprintf(&b, "- slug: %s | title: %s | excerpt: %s\n", r.Slug, r.Title, truncate(r.Excerpt, 150))
		}
	}
	return b.String()
}
