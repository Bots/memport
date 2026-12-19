// Package memory provides PortableMemory, the single front door over
// memport's two tiers: vector-searchable memories, and a wiki of
// markdown pages (often a real Obsidian vault) that recall searches.
//
//	mem, _ := memory.Open("~/.memport", memory.Options{})
//	mem.Remember("my favorite editor is neovim")
//	result, _ := mem.Recall("what is my favorite editor")
//
// Everything underneath is plain local files: vectors.db and
// wiki/*.md under the root directory. Point a fresh agent, on a
// fresh machine, at this one directory, and it has everything --
// that's the entire portability story.
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Bots/memport/internal/chunking"
	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/redact"
	"github.com/Bots/memport/internal/vectorstore"
	"github.com/Bots/memport/internal/wiki"
)

type Options struct {
	Domain      string
	OllamaURL   string              // defaults to $MEMPORT_OLLAMA_URL, $OLLAMA_HOST, then http://localhost:11434
	OllamaModel string              // defaults to $MEMPORT_EMBED_MODEL, then embeddings.DefaultOllamaModel
	Embedder    embeddings.Embedder // overrides Ollama auto-detect entirely (mainly for tests)

	// WikiPath, if set, points the wiki tier at an existing directory
	// (e.g. a real Obsidian vault) instead of <root>/wiki. Lets
	// vectors.db stay under the normal memport root while wiki pages
	// land directly where you actually read them. Non-destructive: if
	// the target already has its own SCHEMA.md/index.md/log.md (e.g. an
	// existing Karpathy-convention vault), those are reused as-is, not
	// overwritten.
	WikiPath string
}

type PortableMemory struct {
	Root     string
	Vector   *vectorstore.Store
	Wiki     *wiki.Store
	Embedder embeddings.Embedder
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
		url, model := opts.OllamaURL, opts.OllamaModel
		if url == "" {
			url = embeddings.OllamaURLFromEnv()
		}
		if model == "" {
			model = embeddings.ModelFromEnv()
		}
		embedder = embeddings.AutoSelect(url, model)
	}

	vs, err := vectorstore.Open(filepath.Join(root, "vectors.db"), embedder)
	if err != nil {
		return nil, fmt.Errorf("memory: vector store: %w", err)
	}
	if err := importFacts(root, vs); err != nil {
		vs.Close()
		return nil, err
	}
	wikiPath := opts.WikiPath
	if wikiPath != "" {
		expanded, err := expandRoot(wikiPath)
		if err != nil {
			vs.Close()
			return nil, err
		}
		wikiPath = expanded
	} else {
		wikiPath = filepath.Join(root, "wiki")
	}
	wk, err := wiki.Open(wikiPath, domain)
	if err != nil {
		vs.Close()
		return nil, fmt.Errorf("memory: wiki store: %w", err)
	}

	return &PortableMemory{
		Root:     root,
		Vector:   vs,
		Wiki:     wk,
		Embedder: embedder,
	}, nil
}

type RememberResult struct {
	Stored       bool   `json:"stored"`
	Reason       string `json:"reason,omitempty"`
	VectorChunks int    `json:"vector_chunks"`
	// Redacted lists the kinds of secret scrubbed out before storing
	// (e.g. "github-token"). Empty when nothing was.
	Redacted []string `json:"redacted,omitempty"`
}

// Remember scrubs text and stores it as vector-searchable memory.
// It never writes wiki pages: pages are notes someone chose to keep,
// and filing one per conversation turn only buried those.
func (m *PortableMemory) Remember(text, source string) (RememberResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return RememberResult{Stored: false, Reason: "empty text"}, nil
	}
	if source == "" {
		source = "unknown"
	}
	// Scrub first, so a secret never reaches storage.
	scrubbed := redact.Text(text)
	all := chunkTurn(scrubbed.Text)
	// The same text saved again (a retried hook, an agent repeating
	// itself) would only crowd recall with copies: keep the first.
	var chunks []string
	for _, c := range all {
		dup, err := m.Vector.HasText(c)
		if err != nil {
			return RememberResult{}, fmt.Errorf("memory: check duplicate: %w", err)
		}
		if !dup {
			chunks = append(chunks, c)
		}
	}
	if len(chunks) == 0 {
		return RememberResult{Stored: false, Reason: "already stored", Redacted: scrubbed.Kinds}, nil
	}
	ids, skipped, err := m.Vector.AddManyNew(chunks, source, "")
	if err != nil {
		return RememberResult{}, fmt.Errorf("memory: embed/store: %w", err)
	}
	if len(ids) == 0 {
		var of int64
		for _, id := range skipped {
			of = id
		}
		return RememberResult{Stored: false, Reason: fmt.Sprintf("already stored (near copy of #%d)", of), Redacted: scrubbed.Kinds}, nil
	}
	chunks = chunks[:len(ids)] // count what was stored
	// Catch up a few chunks saved under another model (say, while Ollama
	// was down), so they rank properly again without a manual reembed.
	// Never toward the hash fallback: that would throw away real vectors.
	if _, hashing := m.Embedder.(*embeddings.HashEmbedder); !hashing {
		m.Vector.ReembedSomeStale(16)
	}
	return RememberResult{Stored: true, VectorChunks: len(chunks), Redacted: scrubbed.Kinds}, nil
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

// Forget moves one vector chunk to the trash by id (ids show in Recent,
// the CLI's `memport recent` and the web UI), restorable for
// vectorstore.TrashDays. Reports whether it existed.
func (m *PortableMemory) Forget(id int64) (bool, error) { return m.ForgetBy(id, "") }

// ForgetBy is Forget, noting who asked ("web", a token's name, "cli").
func (m *PortableMemory) ForgetBy(id int64, by string) (bool, error) {
	return m.Vector.DeleteBy(id, by)
}

// ForgetSource moves every vector chunk stored under source to the
// trash, e.g. one whole agent session ("hook:claude-code:<session>").
func (m *PortableMemory) ForgetSource(source string) (int64, error) {
	return m.ForgetSourceBy(source, "")
}

// ForgetSourceBy is ForgetSource, noting who asked.
func (m *PortableMemory) ForgetSourceBy(source, by string) (int64, error) {
	return m.Vector.DeleteSourceBy(source, by)
}

// Trash lists forgotten memories that can still be restored.
func (m *PortableMemory) Trash() ([]vectorstore.Trashed, error) { return m.Vector.Trash() }

// Restore brings a forgotten memory back from the trash.
func (m *PortableMemory) Restore(id int64, by string) (bool, error) { return m.Vector.Restore(id, by) }

// ForgetLog lists recent forgets, restores and purges, newest first.
func (m *PortableMemory) ForgetLog(limit int) ([]vectorstore.LogEntry, error) {
	return m.Vector.ForgetLog(limit)
}

// Recent lists the newest stored chunks, newest first: what has been
// captured, so it can be checked and forgotten.
func (m *PortableMemory) Recent(limit int, sourcePrefix string) ([]vectorstore.Hit, error) {
	return m.Vector.Recent(limit, sourcePrefix)
}

type RecallResult struct {
	Query       string
	VectorHits  []vectorstore.Hit
	WikiMatches []wiki.SearchResult
}

func (r RecallResult) IsEmpty() bool {
	return len(r.VectorHits) == 0 && len(r.WikiMatches) == 0
}

// AsText renders a single plain-text block an LLM can drop straight
// into context.
func (r RecallResult) AsText() string {
	var parts []string

	if len(r.VectorHits) > 0 {
		var b strings.Builder
		b.WriteString("Related memories:\n")
		for _, h := range r.VectorHits {
			// whole memory (a chunk is at most 800 chars) on one line, with
			// what's needed to judge it and to forget it: id, date, source
			text := strings.Join(strings.Fields(h.Text), " ")
			fmt.Fprintf(&b, "- #%d (%.2f, %s, %s) %s\n", h.ID, h.Score, h.Created.Format("2006-01-02"), h.Source, text)
		}
		parts = append(parts, strings.TrimRight(b.String(), "\n"))
	}

	if len(r.WikiMatches) > 0 {
		var b strings.Builder
		b.WriteString("Wiki pages:\n")
		for _, w := range r.WikiMatches {
			line := cutRunes(w.Line, 200)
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
	result := RecallResult{Query: query}
	// ask for extra, so copies stored by older versions can be dropped
	// and still leave topK results
	hits, err := m.Vector.Search(query, topK*2, "")
	if err != nil {
		return result, fmt.Errorf("memory: vector search: %w", err)
	}
	kept := hits[:0]
	seen := map[string]bool{}
	for _, h := range hits {
		// a score of 0 or less shares nothing with the query: not a match
		if h.Score <= 0 || seen[h.Text] || len(kept) == topK {
			continue
		}
		seen[h.Text] = true
		kept = append(kept, h)
	}
	m.Vector.PreferNewer(kept)
	result.VectorHits = kept
	matches, err := m.Wiki.Search(query)
	if err != nil {
		return result, fmt.Errorf("memory: wiki search: %w", err)
	}
	if len(matches) > topK {
		matches = matches[:topK]
	}
	result.WikiMatches = matches
	return result, nil
}

type Stats struct {
	Root             string   `json:"root,omitempty"`
	VectorChunks     int      `json:"vector_chunks"`
	VectorSources    []string `json:"vector_sources"`
	WikiPages        int      `json:"wiki_pages"`
	Embedder         string   `json:"embedder"`
	EmbedderNote     string   `json:"embedder_note,omitempty"`
	StaleModelChunks int      `json:"stale_model_chunks,omitempty"`
	CapturePaused    bool     `json:"capture_paused"`
}

func (m *PortableMemory) Stats() (Stats, error) {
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
	if vecSources == nil {
		vecSources = []string{}
	}
	note := ""
	if h, ok := m.Embedder.(*embeddings.HashEmbedder); ok && h.Why != "" {
		note = "matching shared words, not meaning, because Ollama couldn't be used: " + h.Why
	}
	return Stats{
		Root:             m.Root,
		EmbedderNote:     note,
		VectorChunks:     vecCount,
		VectorSources:    vecSources,
		WikiPages:        len(pages),
		Embedder:         m.Embedder.Name(),
		StaleModelChunks: staleCount,
		CapturePaused:    m.CapturePaused(),
	}, nil
}

func (m *PortableMemory) Close() error {
	return m.Vector.Close()
}

// Reembed recomputes vectors stored under a different embedding
// model than the current one, so those memories can be recalled again.
func (m *PortableMemory) Reembed() (int, error) { return m.Vector.ReembedStale(32) }

// Review lists every wiki page still carrying the "auto-filed" tag:
// pages filed automatically by older versions that nobody has
// confirmed yet.
func (m *PortableMemory) Review() ([]wiki.UnreviewedPage, error) {
	return m.Wiki.ListUnreviewed()
}

// Confirm marks a page as checked by a person: confidence "high". Strips the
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

// cutRunes shortens s to at most n characters, never splitting one,
// and marks the cut with "…".
func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// chunkSize and chunkOverlap bound one stored piece of a memory.
const (
	chunkSize    = 800
	chunkOverlap = 100
	// turnQuestionMax is how much of a turn's question each later piece
	// of the answer repeats.
	turnQuestionMax = 160
)

// chunkTurn chunks a memory. A captured turn ("User: ...\n\nAssistant:
// ...") too long for one piece keeps its question on every piece: a
// piece from the middle of an answer used to be recalled with nothing
// saying what it answered, and embedded without that context too.
// ChunkTurn splits a turn into the pieces Remember stores, so an
// importer can store a dated turn exactly as a capture would have.
func ChunkTurn(text string) []string { return chunkTurn(text) }

func chunkTurn(text string) []string {
	if len(text) <= chunkSize {
		return chunking.ChunkText(text, chunkSize, chunkOverlap)
	}
	rest, ok := strings.CutPrefix(text, "User: ")
	if !ok {
		return chunking.ChunkText(text, chunkSize, chunkOverlap)
	}
	user, answer, ok := strings.Cut(rest, "\n\nAssistant: ")
	if !ok {
		return chunking.ChunkText(text, chunkSize, chunkOverlap)
	}
	prefix := "User: " + ShortenAtWord(strings.Join(strings.Fields(user), " "), turnQuestionMax) + "\n\nAssistant: "
	if len(prefix) >= chunkSize/2 {
		return chunking.ChunkText(text, chunkSize, chunkOverlap)
	}
	var out []string
	for i, c := range chunking.ChunkText(answer, chunkSize-len(prefix), chunkOverlap) {
		if i > 0 {
			c = "[…] " + c
		}
		out = append(out, prefix+c)
	}
	if len(user) > turnQuestionMax {
		// the question was shortened above; keep it whole once
		out[0] = "User: " + strings.TrimSpace(user) + "\n\nAssistant: " + strings.TrimPrefix(out[0], prefix)
		if len(out[0]) > chunkSize*3/2 {
			return chunking.ChunkText(text, chunkSize, chunkOverlap)
		}
	}
	return out
}

// ShortenAtWord cuts s to at most n bytes at a word boundary, adding
// "…" when it cut.
func ShortenAtWord(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := strings.LastIndex(s[:n], " ")
	if cut < n/2 {
		cut = n
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
	}
	return strings.TrimSpace(s[:cut]) + "…"
}
