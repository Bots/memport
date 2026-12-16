package memory

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Bots/memport/internal/redact"
	"github.com/Bots/memport/internal/vectorstore"
)

// ExportMemory is one stored memory in an export bundle. Created is
// unix seconds (float) so the JSON stays readable by anything, not
// just Go's time format.
type ExportMemory struct {
	ID      int64   `json:"id"`
	Text    string  `json:"text"`
	Source  string  `json:"source"`
	Created float64 `json:"created"`
}

// ExportBundle is the portable JSON snapshot `memport export` writes
// and memport-web's /api/export serves: every memory's text, oldest
// first, plus the wiki page count. Vectors aren't included (they are
// recomputed from the text by whatever model the reader uses) and the
// wiki is already plain markdown, so copy that folder directly.
type ExportBundle struct {
	Memories      []ExportMemory `json:"memories"`
	WikiPageCount int            `json:"wiki_page_count"`
	Root          string         `json:"root,omitempty"`
}

// Export builds the bundle. Shared by the CLI and the web API so the
// two can never disagree about what an export contains.
func (m *PortableMemory) Export() (ExportBundle, error) {
	n, err := m.Vector.Count() // current model only
	if err != nil {
		return ExportBundle{}, err
	}
	stale, err := m.Vector.StaleModelCount()
	if err != nil {
		return ExportBundle{}, err
	}
	hits, err := m.Vector.Recent(n+stale, "")
	if err != nil {
		return ExportBundle{}, err
	}
	mems := make([]ExportMemory, 0, len(hits))
	for i := len(hits) - 1; i >= 0; i-- { // Recent is newest first
		h := hits[i]
		mems = append(mems, ExportMemory{ID: h.ID, Text: h.Text, Source: h.Source, Created: float64(h.Created.UnixNano()) / 1e9})
	}
	pages, err := m.Wiki.ListPages()
	if err != nil {
		return ExportBundle{}, err
	}
	return ExportBundle{Memories: mems, WikiPageCount: len(pages), Root: m.Root}, nil
}

// ImportResult says what Import did.
type ImportResult struct {
	Added    int      `json:"added"`
	Skipped  int      `json:"skipped"` // already stored here, or empty
	Redacted []string `json:"redacted,omitempty"`
}

// MaxImportBatch caps how many memories one Import call takes.
const MaxImportBatch = 200

// Import adds the memories of an export bundle (another machine's, say)
// with their original source and date. Text already stored here is
// skipped, so pushing the same bundle twice adds nothing. Secrets are
// scrubbed again on the way in.
func (m *PortableMemory) Import(mems []ExportMemory) (ImportResult, error) {
	var res ImportResult
	if len(mems) > MaxImportBatch {
		return res, fmt.Errorf("memory: import at most %d memories at a time, got %d", MaxImportBatch, len(mems))
	}
	var items []vectorstore.Dated
	seen := map[string]bool{}
	kinds := map[string]bool{}
	for _, em := range mems {
		text := strings.TrimSpace(em.Text)
		if text == "" {
			res.Skipped++
			continue
		}
		scrubbed := redact.Text(text)
		for _, k := range scrubbed.Kinds {
			kinds[k] = true
		}
		text = scrubbed.Text
		dup, err := m.Vector.HasText(text)
		if err != nil {
			return res, fmt.Errorf("memory: check duplicate: %w", err)
		}
		if dup || seen[text] {
			res.Skipped++
			continue
		}
		seen[text] = true
		source := em.Source
		if source == "" {
			source = "import"
		}
		created := em.Created
		if created <= 0 {
			created = float64(time.Now().UnixNano()) / 1e9
		}
		items = append(items, vectorstore.Dated{Text: text, Source: source, Created: created})
	}
	if _, err := m.Vector.AddDated(items); err != nil {
		return res, fmt.Errorf("memory: import: %w", err)
	}
	res.Added = len(items)
	for k := range kinds {
		res.Redacted = append(res.Redacted, k)
	}
	sort.Strings(res.Redacted)
	return res, nil
}
