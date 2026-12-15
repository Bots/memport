package memory

import (
	"testing"

	"github.com/Bots/memport/internal/embeddings"
)

// realModel stands in for Ollama: hash vectors under another name.
type realModel struct{ *embeddings.HashEmbedder }

func (realModel) Name() string { return "real-model" }

// Memories saved while only the fallback was available catch up to the
// real model a few at a time as new ones are saved; the fallback never
// overwrites real vectors.
func TestRememberCatchesUpOutageMemories(t *testing.T) {
	root := t.TempDir()
	down, err := Open(root, Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{"saved during the outage one", "saved during the outage two"} {
		if _, err := down.Remember(x, "test"); err != nil {
			t.Fatal(err)
		}
	}
	down.Close()

	up, err := Open(root, Options{Embedder: realModel{embeddings.NewHashEmbedder()}})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := up.Vector.StaleModelCount(); n != 2 {
		t.Fatalf("stale before: %d", n)
	}
	if _, err := up.Remember("ollama is back", "test"); err != nil {
		t.Fatal(err)
	}
	if n, _ := up.Vector.StaleModelCount(); n != 0 {
		t.Fatalf("stale after a save: %d", n)
	}
	up.Close()

	down, err = Open(root, Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	defer down.Close()
	if _, err := down.Remember("down again", "test"); err != nil {
		t.Fatal(err)
	}
	if n, _ := down.Vector.StaleModelCount(); n != 3 {
		t.Fatalf("fallback rewrote real vectors: %d stale, want 3", n)
	}
}
