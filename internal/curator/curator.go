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
	Action    string // "promote" | "merge" | "discard" | "keep"
	MergeInto string // slug, only meaningful for "merge"
	Reasoning string
}

// ParseDecision reads a model's response. The primary format is
// plain labeled lines (ACTION:/MERGE_INTO:/REASONING:), not JSON --
// small local models reliably fail to escape quote marks inside a
// JSON string (a real failure seen live: a REASONING value quoting
// the word "needs review" produced invalid JSON and the page was
// left flagged instead of reviewed). Labeled lines have nothing to
// escape, so that entire failure class doesn't exist for them. A
// strict-JSON fallback is kept second for models that ignore the
// format instructions and emit JSON anyway.
func ParseDecision(raw string) (Decision, error) {
	if d, ok := parseLineFormat(raw); ok {
		if err := validateDecision(d); err != nil {
			return Decision{}, err
		}
		return d, nil
	}
	d, err := parseJSONFallback(raw)
	if err != nil {
		return Decision{}, fmt.Errorf("curator: no parseable decision (tried labeled lines, then JSON): %w", err)
	}
	if err := validateDecision(d); err != nil {
		return Decision{}, err
	}
	return d, nil
}

func validateDecision(d Decision) error {
	switch d.Action {
	case "promote", "merge", "discard", "keep":
	default:
		return fmt.Errorf("curator: unknown action %q", d.Action)
	}
	if d.Action == "merge" && strings.TrimSpace(d.MergeInto) == "" {
		return fmt.Errorf("curator: action \"merge\" with empty merge_into")
	}
	return nil
}

// parseLineFormat scans for ACTION:/MERGE_INTO:/REASONING: labeled
// lines, in any order, tolerating a model that keeps rambling after
// REASONING: on following lines (those get folded into the reasoning
// text rather than dropped). Also tolerates a model that drops the
// literal "ACTION:" label and just writes the bare keyword instead
// ("promote: some reason" or just "keep" on its own line) -- small
// local models reliably do this despite explicit instructions not
// to, so treating it as a format violation worth failing on would
// defeat the point of moving off JSON in the first place. Returns
// ok=false only if no action keyword was found in any form, so
// ParseDecision knows to try the JSON fallback.
func parseLineFormat(raw string) (Decision, bool) {
	var d Decision
	var reasonParts []string
	inReasoning := false
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		switch {
		case strings.HasPrefix(lower, "action:"):
			d.Action = strings.ToLower(strings.TrimSpace(trimmed[len("action:"):]))
			inReasoning = false
		case strings.HasPrefix(lower, "merge_into:"):
			d.MergeInto = strings.TrimSpace(trimmed[len("merge_into:"):])
			inReasoning = false
		case strings.HasPrefix(lower, "reasoning:"):
			reasonParts = append(reasonParts, strings.TrimSpace(trimmed[len("reasoning:"):]))
			inReasoning = true
		case d.Action == "" && bareActionRe.MatchString(trimmed):
			m := bareActionRe.FindStringSubmatch(trimmed)
			d.Action = strings.ToLower(m[1])
			if rest := strings.TrimSpace(m[2]); rest != "" {
				reasonParts = append(reasonParts, rest)
			}
			inReasoning = false
		case inReasoning && trimmed != "":
			reasonParts = append(reasonParts, trimmed)
		}
	}
	d.Reasoning = strings.TrimSpace(strings.Join(reasonParts, " "))
	return d, d.Action != ""
}

var bareActionRe = regexp.MustCompile(`(?i)^(promote|merge|discard|keep)\s*:?\s*(.*)$`)

var jsonBlockRe = regexp.MustCompile(`(?s)\{.*\}`)

type jsonDecision struct {
	Action    string `json:"action"`
	MergeInto string `json:"merge_into"`
	Reasoning string `json:"reasoning"`
}

func parseJSONFallback(raw string) (Decision, error) {
	m := jsonBlockRe.FindString(raw)
	if m == "" {
		return Decision{}, fmt.Errorf("no JSON object in model output: %q", truncate(raw, 200))
	}
	var jd jsonDecision
	if err := json.Unmarshal([]byte(m), &jd); err != nil {
		return Decision{}, fmt.Errorf("invalid decision JSON: %w (raw: %q)", err, truncate(m, 200))
	}
	return Decision{Action: jd.Action, MergeInto: jd.MergeInto, Reasoning: jd.Reasoning}, nil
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
// this package worth pinning down with a test. Asks for labeled
// lines, not JSON: see ParseDecision's doc comment for why.
func BuildPrompt(draftTitle, draftBody string, related []RelatedPage) string {
	var b strings.Builder
	b.WriteString("You are reviewing one auto-filed wiki note before it gets trusted.\n")
	b.WriteString("Respond in EXACTLY this format, three lines, nothing else, no markdown, no code fence, no extra commentary:\n")
	b.WriteString("ACTION: <promote|merge|discard|keep>\n")
	b.WriteString("MERGE_INTO: <slug-or-leave-blank>\n")
	b.WriteString("REASONING: <one short plain-text sentence>\n\n")
	b.WriteString("Replace those example values with your real decision. ACTION must be exactly one word: promote, merge, discard, or keep. REASONING is plain text -- do not wrap it in quote marks.\n\n")
	b.WriteString("promote: a real, standalone, substantial note worth keeping as its own page.\n")
	b.WriteString("merge: duplicates or extends one of the related pages below -- fold it in instead of keeping two pages on the same thing. Set MERGE_INTO to that page's slug.\n")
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
