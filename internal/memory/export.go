package memory

// ExportFact is one structured fact in an export bundle. Updated is
// unix seconds (float) so the JSON stays readable by anything, not
// just Go's time format.
type ExportFact struct {
	Entity  string  `json:"entity"`
	Key     string  `json:"key"`
	Value   string  `json:"value"`
	Source  string  `json:"source"`
	Updated float64 `json:"updated"`
}

// ExportBundle is the portable JSON snapshot `memport export` writes
// and memport-web's /api/export serves: every fact plus counts for
// the vector and wiki tiers. vectors.db is binary and the wiki is
// already plain markdown, so neither is inlined here -- copy those
// files directly for a full move.
type ExportBundle struct {
	Facts            []ExportFact `json:"facts"`
	VectorChunkCount int          `json:"vector_chunk_count"`
	WikiPageCount    int          `json:"wiki_page_count"`
	Root             string       `json:"root,omitempty"`
}

// Export builds the bundle. Shared by the CLI and the web API so the
// two can never disagree about what an export contains.
func (m *PortableMemory) Export() (ExportBundle, error) {
	entities, err := m.Structured.AllEntities()
	if err != nil {
		return ExportBundle{}, err
	}
	facts := []ExportFact{}
	for _, e := range entities {
		fl, err := m.Structured.EntityFacts(e)
		if err != nil {
			return ExportBundle{}, err
		}
		for _, f := range fl {
			facts = append(facts, ExportFact{
				Entity: f.Entity, Key: f.Key, Value: f.Value,
				Source: f.Source, Updated: float64(f.Updated.UnixNano()) / 1e9,
			})
		}
	}
	vecCount, err := m.Vector.Count()
	if err != nil {
		return ExportBundle{}, err
	}
	pages, err := m.Wiki.ListPages()
	if err != nil {
		return ExportBundle{}, err
	}
	return ExportBundle{Facts: facts, VectorChunkCount: vecCount, WikiPageCount: len(pages), Root: m.Root}, nil
}
