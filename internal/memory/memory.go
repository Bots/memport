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
	"strings"

	"github.com/Bots/memport/internal/chunking"
	"github.com/Bots/memport/internal/embeddings"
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
		Router:     router.New(),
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

	decision := m.Router.RouteWrite(text)
	result := RememberResult{Stored: true}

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
		body := text + "\n\n*(auto-filed, confidence: low, needs review)*"
		if _, err := m.Wiki.WritePage(title, body, "queries", []string{"auto-filed"}, source); err != nil {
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
	return m.Structured.Set(entity, key, value, source)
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
			fmt.Fprintf(&b, "- [%s/%s] %s\n", w.Category, w.Slug, line)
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
	Root             string   `json:"root"`
	Facts            int      `json:"facts"`
	Entities         []string `json:"entities"`
	VectorChunks     int      `json:"vector_chunks"`
	VectorSources    []string `json:"vector_sources"`
	WikiPages        int      `json:"wiki_pages"`
	Embedder         string   `json:"embedder"`
	StaleModelChunks int      `json:"stale_model_chunks,omitempty"`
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
	}, nil
}

func (m *PortableMemory) Close() error {
	if err := m.Structured.Close(); err != nil {
		return err
	}
	return m.Vector.Close()
}
