package vectorstore

import (
	"testing"
)

// fixedEmbedder lets tests control dimension/name directly, simulating
// an "embedder swap" (e.g. Ollama was up, then went down and memport
// fell back to the hash embedder) without needing a real Ollama
// instance.
type fixedEmbedder struct {
	name string
	dim  int
}

func (f fixedEmbedder) Embed(texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		v := make([]float32, f.dim)
		v[0] = 1 // trivial, deterministic, non-zero vector
		out[i] = v
	}
	return out, nil
}
func (f fixedEmbedder) Dim() int     { return f.dim }
func (f fixedEmbedder) Name() string { return f.name }

func TestSearchExcludesChunksFromADifferentEmbedder(t *testing.T) {
	path := t.TempDir() + "/vectors.db"

	// Write one chunk under "model-a" (e.g. real Ollama embeddings).
	storeA, err := Open(path, fixedEmbedder{name: "model-a", dim: 8})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storeA.Add("embedded under model a", "test", ""); err != nil {
		t.Fatal(err)
	}
	if err := storeA.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen as if the embedder fell back (e.g. Ollama went down) to
	// a different model/dimension. This must not error (AutoSelect's
	// whole point is to degrade, not hard-fail) and must not return
	// garbage cross-model similarity scores.
	storeB, err := Open(path, fixedEmbedder{name: "model-b", dim: 4})
	if err != nil {
		t.Fatalf("Open must not fail on an embedder switch, got: %v", err)
	}
	defer storeB.Close()

	if _, err := storeB.Add("embedded under model b", "test", ""); err != nil {
		t.Fatal(err)
	}

	hits, err := storeB.Search("anything", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected exactly 1 hit (only model-b's own chunk), got %d: %+v", len(hits), hits)
	}
	if hits[0].Text != "embedded under model b" {
		t.Fatalf("got the wrong chunk back: %+v", hits[0])
	}

	stale, err := storeB.StaleModelCount()
	if err != nil {
		t.Fatal(err)
	}
	if stale != 1 {
		t.Fatalf("expected 1 stale (model-a) chunk reported, got %d", stale)
	}

	count, err := storeB.Count()
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("Count() should only count the active model's chunks, got %d", count)
	}
}

func TestSearchRecoversOldChunksWhenOriginalEmbedderReturns(t *testing.T) {
	path := t.TempDir() + "/vectors.db"

	storeA, err := Open(path, fixedEmbedder{name: "model-a", dim: 8})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storeA.Add("original embedding", "test", ""); err != nil {
		t.Fatal(err)
	}
	if err := storeA.Close(); err != nil {
		t.Fatal(err)
	}

	// Simulate Ollama coming back: reopen with the SAME model name.
	storeAgain, err := Open(path, fixedEmbedder{name: "model-a", dim: 8})
	if err != nil {
		t.Fatal(err)
	}
	defer storeAgain.Close()

	hits, err := storeAgain.Search("anything", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Text != "original embedding" {
		t.Fatalf("expected the original chunk to be searchable again, got %+v", hits)
	}
}
