package vectorstore

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bots/memport/internal/embeddings"
)

// otherModel stands in for a different embedding model: same text,
// unrelated vectors (and a different size).
type otherModel struct{}

func (otherModel) Name() string { return "other-model" }
func (otherModel) Dim() int     { return 8 }
func (otherModel) Embed(texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		v := make([]float32, 8)
		v[i%8] = 1
		out[i] = v
	}
	return out, nil
}

// newModel stands in for a real model the store moved to: hash vectors
// under its own name, so it isn't treated as the fallback.
type newModel struct{ *embeddings.HashEmbedder }

func (newModel) Name() string { return "new-model" }

func TestReembedStale(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vectors.db")
	old, err := Open(path, otherModel{})
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{
		"the staging cluster runs on three nodes in helsinki",
		"my editor is neovim with gopls",
		"deploy keys rotate monthly",
	}
	for _, x := range texts {
		if _, err := old.Add(x, "laptop", "t"); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	s, err := Open(path, newModel{embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n, _ := s.StaleModelCount(); n != 3 {
		t.Fatalf("stale before: %d", n)
	}
	found := func() bool {
		hits, _ := s.Search("which editor do I use, neovim?", 1, "")
		return len(hits) > 0 && strings.Contains(hits[0].Text, "neovim") && hits[0].Score > 0.2
	}
	if found() {
		t.Fatal("old-model vector matched; the test isn't testing anything")
	}
	n, err := s.ReembedStale(2) // two batches
	if err != nil || n != 3 {
		t.Fatalf("reembed: %d %v", n, err)
	}
	if n, _ := s.StaleModelCount(); n != 0 {
		t.Fatalf("stale after: %d", n)
	}
	if !found() {
		t.Fatal("re-embedded memory still not found")
	}
	all, _ := s.All()
	if len(all) != 3 || all[1].Text != texts[1] || all[1].Source != "laptop" {
		t.Fatalf("text or source changed: %+v", all)
	}
	if n, _ := s.ReembedStale(0); n != 0 {
		t.Fatalf("second run re-embedded %d", n)
	}
}

// With the hash fallback (Ollama down), memories saved under a real
// model are still found: they're hashed on the spot, not skipped.
func TestFallbackSearchFindsOtherModelChunks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vectors.db")
	old, err := Open(path, otherModel{})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{"the staging cluster runs on three nodes in helsinki", "my editor is neovim with gopls"} {
		if _, err := old.Add(x, "laptop", ""); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()

	s, err := Open(path, embeddings.NewHashEmbedder())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	hits, err := s.Search("which editor do I use, neovim?", 1, "")
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Text, "neovim") {
		t.Fatalf("got %+v %v", hits, err)
	}
	if n, _ := s.StaleModelCount(); n != 2 {
		t.Fatalf("search rewrote stored vectors: %d stale left", n)
	}
}
