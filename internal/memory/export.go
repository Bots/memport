package memory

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
