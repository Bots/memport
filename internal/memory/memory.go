// Package memory provides PortableMemory, the single front door over
// all three tiers.
//
//	mem, _ := memory.Open("~/.memport", memory.Options{})
//	mem.Remember("my favorite editor is neovim")
//	result, _ := mem.Recall("what is my favorite editor")
//
// Everything underneath is plain local files: facts.db, vectors.db,
// wiki/*.md under the root directory. Point a fresh agent, on a
// fresh machine, at this one directory, and it has everything --
// that's the entire portability story.
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Bots/memport/internal/chunking"
	"github.com/Bots/memport/internal/curator"
	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/redact"
	"github.com/Bots/memport/internal/router"
	"github.com/Bots/memport/internal/structured"
	"github.com/Bots/memport/internal/vectorstore"
	"github.com/Bots/memport/internal/wiki"
)

type Options struct {
	Domain      string
	OllamaURL   string              // defaults to http://localhost:11434
	OllamaModel string              // defaults to embeddings.DefaultOllamaModel
	Embedder    embeddings.Embedder // overrides Ollama auto-detect entirely (mainly for tests)

	// WikiPath, if set, points the wiki tier at an existing directory
	// (e.g. a real Obsidian vault) instead of <root>/wiki. Lets facts.db
	// and vectors.db stay under the normal memport root while wiki pages
	// land directly where you actually read them. Non-destructive: if
	// the target already has its own SCHEMA.md/index.md/log.md (e.g. an
	// existing Karpathy-convention vault), those are reused as-is, not
	// overwritten.
	WikiPath string

	// WikiThreshold overrides the router's character-count cutoff for
	// flagging a note as wiki-worthy. <= 0 uses
	// router.DefaultWikiLengthThreshold. Exposed because that default
	// is a guess, not a measurement -- callers who've found a better
	// number for their own notes shouldn't be stuck with ours.
	WikiThreshold int
}

type PortableMemory struct {
	Root       string
	Structured *structured.Store
	Vector     *vectorstore.Store
	Wiki       *wiki.Store
	Router     *router.Router
	Embedder   embeddings.Embedder
}

func expandRoot(root string) (string, error) {
	if strings.HasPrefix(root, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, strings.TrimPrefix(root, "~"))
	}
	return root, nil
}

func Open(root string, opts Options) (*PortableMemory, error) {
	root, err := expandRoot(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}

	domain := opts.Domain
	if domain == "" {
		domain = "personal memory"
	}

	embedder := opts.Embedder
	if embedder == nil {
		embedder = embeddings.AutoSelect(opts.OllamaURL, opts.OllamaModel)
	}

	st, err := structured.Open(filepath.Join(root, "facts.db"))
	if err != nil {
		return nil, fmt.Errorf("memory: structured store: %w", err)
	}
	vs, err := vectorstore.Open(filepath.Join(root, "vectors.db"), embedder)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("memory: vector store: %w", err)
	}
	wikiPath := opts.WikiPath
	if wikiPath != "" {
		expanded, err := expandRoot(wikiPath)
		if err != nil {
			st.Close()
			vs.Close()
			return nil, err
		}
		wikiPath = expanded
	} else {
		wikiPath = filepath.Join(root, "wiki")
	}
	wk, err := wiki.Open(wikiPath, domain)
	if err != nil {
		st.Close()
		vs.Close()
		return nil, fmt.Errorf("memory: wiki store: %w", err)
	}

	return &PortableMemory{
		Root:       root,
		Structured: st,
		Vector:     vs,
		Wiki:       wk,
		Router:     router.New(opts.WikiThreshold),
		Embedder:   embedder,
	}, nil
}

type RememberResult struct {
	Stored        bool     `json:"stored"`
	Reason        string   `json:"reason,omitempty"`
	FactsWritten  []string `json:"facts_written"`
	VectorChunks  int      `json:"vector_chunks"`
	WikiSuggested bool     `json:"wiki_suggested"`
	WikiTitleHint string   `json:"wiki_title_hint,omitempty"`
	// Redacted lists the kinds of secret scrubbed out before storing
	// (e.g. "github-token"). Empty when nothing was.
	Redacted []string `json:"redacted,omitempty"`
}

// Remember routes and stores text across whichever tiers fit.
func (m *PortableMemory) Remember(text, entity, source string) (RememberResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return RememberResult{Stored: false, Reason: "empty text"}, nil
	}
	if entity == "" {
		entity = "self"
	}
	if source == "" {
		source = "unknown"
	}

	// Scrub before routing, so a secret can't reach any tier: not a
	// fact value, not a vector chunk, not a wiki page.
	scrubbed := redact.Text(text)
	text = scrubbed.Text

	decision := m.Router.RouteWrite(text)
	result := RememberResult{Stored: true, Redacted: scrubbed.Kinds}

	for _, fact := range decision.Facts {
		if err := m.Structured.Set(fact.Entity, fact.Key, fact.Value, source); err != nil {
			return result, fmt.Errorf("memory: set fact: %w", err)
		}
		result.FactsWritten = append(result.FactsWritten, fmt.Sprintf("%s.%s = %s", fact.Entity, fact.Key, fact.Value))
	}

	if decision.StoreInVector {
		chunks := chunking.ChunkText(text, 800, 100)
		if _, err := m.Vector.AddMany(chunks, source, ""); err != nil {
			return result, fmt.Errorf("memory: embed/store: %w", err)
		}
		result.VectorChunks = len(chunks)
	}

	if decision.SuggestWiki {
		result.WikiSuggested = true
		result.WikiTitleHint = decision.WikiTitleHint
		title := decision.WikiTitleHint
		if title == "" {
			title = "untitled note"
		}
		meta := map[string]string{"confidence": "low"}
		if _, err := m.Wiki.WritePageMeta(title, text, "queries", []string{"auto-filed"}, source, meta); err != nil {
			return result, fmt.Errorf("memory: wiki write: %w", err)
		}
	}

	return result, nil
}

// SetFact bypasses the router entirely, for callers that already
// know this is a structured fact.
func (m *PortableMemory) SetFact(entity, key, value, source string) error {
	if source == "" {
		source = "manual"
	}
	return m.Structured.Set(entity, key, redact.Text(value).Text, source)
}

// pauseFile marks automatic capture as paused. A file, not a setting
// in a database, so every process (hooks, MCP server, web UI) sees
// the same state and a user can check or clear it with plain ls/rm.
const pauseFile = "capture-paused"

// CapturePaused reports whether automatic capture (agent hooks, an
// agent's own memport_remember calls) is switched off. Things a person
// stores by hand are never blocked.
func (m *PortableMemory) CapturePaused() bool {
	_, err := os.Stat(filepath.Join(m.Root, pauseFile))
	return err == nil
}

// SetCapturePaused switches automatic capture off (true) or on.
func (m *PortableMemory) SetCapturePaused(paused bool) error {
	path := filepath.Join(m.Root, pauseFile)
	if !paused {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("memory: resume capture: %w", err)
		}
		return nil
	}
	if err := os.WriteFile(path, []byte("automatic capture paused; delete this file or run `memport resume` to turn it back on\n"), 0o644); err != nil {
		return fmt.Errorf("memory: pause capture: %w", err)
	}
	return nil
}

// Forget deletes one vector chunk by id (ids show in Recent, the
// CLI's `memport recent` and the web UI). Reports whether it existed.
func (m *PortableMemory) Forget(id int64) (bool, error) {
	return m.Vector.Delete(id)
}

// ForgetSource deletes every vector chunk stored under source, e.g.
// one whole agent session ("hook:claude-code:<session>").
func (m *PortableMemory) ForgetSource(source string) (int64, error) {
	return m.Vector.DeleteSource(source)
}

// DeleteFact removes one structured fact. Reports whether it existed.
func (m *PortableMemory) DeleteFact(entity, key string) (bool, error) {
	return m.Structured.Delete(entity, key)
}

// Recent lists the newest stored chunks, newest first: what has been
// captured, so it can be checked and forgotten.
func (m *PortableMemory) Recent(limit int, sourcePrefix string) ([]vectorstore.Hit, error) {
	return m.Vector.Recent(limit, sourcePrefix)
}

func (m *PortableMemory) GetFact(entity, key string) (*structured.Fact, error) {
	return m.Structured.Get(entity, key)
}

type RecallResult struct {
	Query       string
	Facts       []structured.Fact
	VectorHits  []vectorstore.Hit
	WikiMatches []wiki.SearchResult
}

func (r RecallResult) IsEmpty() bool {
	return len(r.Facts) == 0 && len(r.VectorHits) == 0 && len(r.WikiMatches) == 0
}

// AsText renders a single plain-text block an LLM can drop straight
// into context.
func (r RecallResult) AsText() string {
	var parts []string

	if len(r.Facts) > 0 {
		var b strings.Builder
		b.WriteString("Known facts:\n")
		for _, f := range r.Facts {
			fmt.Fprintf(&b, "- %s.%s = %s\n", f.Entity, f.Key, f.Value)
		}
		parts = append(parts, strings.TrimRight(b.String(), "\n"))
	}

	if len(r.VectorHits) > 0 {
		var b strings.Builder
		b.WriteString("Related memories:\n")
		for _, h := range r.VectorHits {
			text := h.Text
			if len(text) > 200 {
				text = text[:200]
			}
			fmt.Fprintf(&b, "- (%.2f) %s\n", h.Score, text)
		}
		parts = append(parts, strings.TrimRight(b.String(), "\n"))
	}

	if len(r.WikiMatches) > 0 {
		var b strings.Builder
		b.WriteString("Wiki pages:\n")
		for _, w := range r.WikiMatches {
			line := w.Line
			if len(line) > 150 {
				line = line[:150]
			}
			if label := w.TrustLabel(); label != "" {
				fmt.Fprintf(&b, "- [%s/%s] (%s) %s\n", w.Category, w.Slug, label, line)
			} else {
				fmt.Fprintf(&b, "- [%s/%s] %s\n", w.Category, w.Slug, line)
			}
		}
		parts = append(parts, strings.TrimRight(b.String(), "\n"))
	}

	if len(parts) == 0 {
		return "(nothing found)"
	}
	return strings.Join(parts, "\n\n")
}

func (m *PortableMemory) Recall(query string, topK int) (RecallResult, error) {
	if topK <= 0 {
		topK = 5
	}
	plan := m.Router.RouteRead(query)
	result := RecallResult{Query: query}

	if plan.CheckStructured && plan.StructuredHint[1] != "" {
		entity, key := plan.StructuredHint[0], plan.StructuredHint[1]
		fact, err := m.Structured.Get(entity, key)
		if err != nil {
			return result, fmt.Errorf("memory: get fact: %w", err)
		}
		if fact != nil {
			result.Facts = append(result.Facts, *fact)
		} else {
			matches, err := m.Structured.SearchKeys(key)
			if err != nil {
				return result, fmt.Errorf("memory: search keys: %w", err)
			}
			result.Facts = append(result.Facts, matches...)
		}
	}

	if plan.CheckVector {
		hits, err := m.Vector.Search(query, topK, "")
		if err != nil {
			return result, fmt.Errorf("memory: vector search: %w", err)
		}
		result.VectorHits = hits
	}

	if plan.CheckWiki {
		matches, err := m.Wiki.Search(query)
		if err != nil {
			return result, fmt.Errorf("memory: wiki search: %w", err)
		}
		if len(matches) > topK {
			matches = matches[:topK]
		}
		result.WikiMatches = matches
	}

	return result, nil
}

type Stats struct {
	Root             string   `json:"root,omitempty"`
	Facts            int      `json:"facts"`
	Entities         []string `json:"entities"`
	VectorChunks     int      `json:"vector_chunks"`
	VectorSources    []string `json:"vector_sources"`
	WikiPages        int      `json:"wiki_pages"`
	Embedder         string   `json:"embedder"`
	StaleModelChunks int      `json:"stale_model_chunks,omitempty"`
	CapturePaused    bool     `json:"capture_paused"`
}

func (m *PortableMemory) Stats() (Stats, error) {
	factCount, err := m.Structured.Count()
	if err != nil {
		return Stats{}, err
	}
	entities, err := m.Structured.AllEntities()
	if err != nil {
		return Stats{}, err
	}
	vecCount, err := m.Vector.Count()
	if err != nil {
		return Stats{}, err
	}
	vecSources, err := m.Vector.Sources()
	if err != nil {
		return Stats{}, err
	}
	staleCount, err := m.Vector.StaleModelCount()
	if err != nil {
		return Stats{}, err
	}
	pages, err := m.Wiki.ListPages()
	if err != nil {
		return Stats{}, err
	}
	return Stats{
		Root:             m.Root,
		Facts:            factCount,
		Entities:         entities,
		VectorChunks:     vecCount,
		VectorSources:    vecSources,
		WikiPages:        len(pages),
		Embedder:         m.Embedder.Name(),
		StaleModelChunks: staleCount,
		CapturePaused:    m.CapturePaused(),
	}, nil
}

func (m *PortableMemory) Close() error {
	if err := m.Structured.Close(); err != nil {
		return err
	}
	return m.Vector.Close()
}

// Reembed recomputes vectors stored under a different embedding
// model than the current one, so those memories can be recalled again.
func (m *PortableMemory) Reembed() (int, error) { return m.Vector.ReembedStale(32) }

// Review lists every wiki page still carrying the "auto-filed" tag:
// the queue a curation pass is meant to work through. Pure read, no
// LLM call, so it's always available even with no Ollama running.
func (m *PortableMemory) Review() ([]wiki.UnreviewedPage, error) {
	return m.Wiki.ListUnreviewed()
}

// CurateOutcome records what happened to one unreviewed page during
// a Curate run, independent of whether the chat model's decision
// could actually be applied (ApplyErr is set when it couldn't, the
// page is left untouched in that case).
type CurateOutcome struct {
	Category  string
	Slug      string
	Title     string
	Action    string
	MergeInto string
	Reasoning string
	DryRun    bool
	ApplyErr  string
}

// Curate runs one review pass: for every unreviewed page, ask chat
// for a decision (promote/merge/discard/keep) with related existing
// pages as context, then apply it. dryRun reports decisions without
// touching any files -- use it to sanity-check a model's judgment
// before trusting it to delete things.
//
// This is a second opinion, not verification: a promoted page's
// confidence moves from "low" to "medium", never straight to "high".
// Only Confirm (a human action) reaches "high".
func (m *PortableMemory) Curate(chat *curator.ChatClient, dryRun bool) ([]CurateOutcome, error) {
	pending, err := m.Wiki.ListUnreviewed()
	if err != nil {
		return nil, fmt.Errorf("memory: list unreviewed: %w", err)
	}
	allPages, err := m.Wiki.ListPages()
	if err != nil {
		return nil, fmt.Errorf("memory: list pages: %w", err)
	}

	var outcomes []CurateOutcome
	for _, page := range pending {
		fm, found, err := m.Wiki.ReadFrontmatter(page.Category, page.Slug)
		if err != nil || !found {
			continue
		}

		related := relatedPages(m, page.Slug, fm.Fields["title"]+" "+fm.Body, allPages)
		prompt := curator.BuildPrompt(fm.Fields["title"], fm.Body, related)

		raw, err := chat.Complete(prompt)
		if err != nil {
			return outcomes, fmt.Errorf("memory: curate %s/%s: %w", page.Category, page.Slug, err)
		}
		decision, err := curator.ParseDecision(raw)
		if err != nil {
			outcomes = append(outcomes, CurateOutcome{
				Category: page.Category, Slug: page.Slug, Title: fm.Fields["title"],
				Action: "keep", Reasoning: "model output unparseable, left flagged: " + err.Error(),
				DryRun: dryRun,
			})
			continue
		}

		outcome := CurateOutcome{
			Category: page.Category, Slug: page.Slug, Title: fm.Fields["title"],
			Action: decision.Action, MergeInto: decision.MergeInto, Reasoning: decision.Reasoning,
			DryRun: dryRun,
		}
		if !dryRun {
			if applyErr := applyCurationDecision(m, page, decision, allPages); applyErr != nil {
				outcome.ApplyErr = applyErr.Error()
			}
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, nil
}

func relatedPages(m *PortableMemory, selfSlug, queryText string, allPages []wiki.PageRef) []curator.RelatedPage {
	queryTokens := tokenSet(queryText)
	type scored struct {
		page  curator.RelatedPage
		score int
	}
	var candidates []scored
	for _, p := range allPages {
		if p.Slug == selfSlug {
			continue
		}
		fm, found, err := m.Wiki.ReadFrontmatter(p.Category, p.Slug)
		if err != nil || !found || hasAutoFiledTag(fm.Tags) {
			continue // don't suggest merging into another unreviewed draft
		}
		score := overlapScore(queryTokens, tokenSet(fm.Fields["title"]+" "+fm.Body))
		candidates = append(candidates, scored{
			page:  curator.RelatedPage{Slug: p.Slug, Title: fm.Fields["title"], Excerpt: fm.Body},
			score: score,
		})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].score > candidates[j].score })
	var related []curator.RelatedPage
	for _, c := range candidates {
		if c.score <= 0 || len(related) >= 5 {
			break
		}
		related = append(related, c.page)
	}
	return related
}

var tokenRe = regexp.MustCompile(`[a-z0-9]+`)

func tokenSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, t := range tokenRe.FindAllString(strings.ToLower(s), -1) {
		if len(t) > 2 { // skip noise like "a", "is", "to"
			out[t] = true
		}
	}
	return out
}

func overlapScore(a, b map[string]bool) int {
	n := 0
	for t := range a {
		if b[t] {
			n++
		}
	}
	return n
}

func hasAutoFiledTag(tags []string) bool {
	for _, t := range tags {
		if t == "auto-filed" {
			return true
		}
	}
	return false
}

func applyCurationDecision(m *PortableMemory, page wiki.UnreviewedPage, d curator.Decision, allPages []wiki.PageRef) error {
	switch d.Action {
	case "promote":
		return m.Wiki.UpdateFrontmatter(page.Category, page.Slug,
			map[string]string{"confidence": "medium"}, []string{"agent-reviewed"})

	case "merge":
		targetCategory := ""
		for _, p := range allPages {
			if p.Slug == d.MergeInto {
				targetCategory = p.Category
				break
			}
		}
		if targetCategory == "" {
			return fmt.Errorf("merge_into slug %q not found among existing pages", d.MergeInto)
		}
		fm, found, err := m.Wiki.ReadFrontmatter(page.Category, page.Slug)
		if err != nil || !found {
			return fmt.Errorf("re-reading draft before merge: %w", err)
		}
		addition := fmt.Sprintf("(merged from %q, agent-reviewed, confidence: low)\n\n%s", fm.Fields["title"], fm.Body)
		if err := m.Wiki.AppendBody(targetCategory, d.MergeInto, addition); err != nil {
			return fmt.Errorf("appending to %s: %w", d.MergeInto, err)
		}
		return m.Wiki.DeletePage(page.Category, page.Slug, "merged into "+d.MergeInto)

	case "discard":
		return m.Wiki.DeletePage(page.Category, page.Slug, d.Reasoning)

	case "keep":
		return nil // leave flagged, no-op

	default:
		return fmt.Errorf("unknown action %q", d.Action)
	}
}

// Confirm is the human-only path to "high" confidence: an agent's own
// review (Curate) can only ever reach "medium". Strips the
// auto-filed/agent-reviewed provenance tags and replaces them with
// human-confirmed, so it's visible in the page itself who actually
// vouched for it.
func (m *PortableMemory) Confirm(category, slug string) error {
	fm, found, err := m.Wiki.ReadFrontmatter(category, slug)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("memory: no such page %s/%s", category, slug)
	}
	newTags := make([]string, 0, len(fm.Tags)+1)
	for _, t := range fm.Tags {
		if t == "auto-filed" || t == "agent-reviewed" {
			continue
		}
		newTags = append(newTags, t)
	}
	newTags = append(newTags, "human-confirmed")
	return m.Wiki.UpdateFrontmatter(category, slug, map[string]string{"confidence": "high"}, newTags)
}
