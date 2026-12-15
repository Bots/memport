package memory

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Bots/memport/internal/embeddings"
)

func TestRememberSkipsTextAlreadyStored(t *testing.T) {
	m, err := Open(t.TempDir(), Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	text := "We deploy the api with blue-green on Fridays."
	if r, _ := m.Remember(text, "a"); !r.Stored {
		t.Fatalf("first save not stored: %+v", r)
	}
	r, err := m.Remember(text, "b")
	if err != nil || r.Stored || r.Reason != "already stored" {
		t.Fatalf("second save: %+v %v", r, err)
	}
	if n, _ := m.Vector.Count(); n != 1 {
		t.Fatalf("%d chunks stored, want 1", n)
	}
}

func TestRecallCollapsesCopiesFromOlderVersions(t *testing.T) {
	m, err := Open(t.TempDir(), Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	// older versions stored repeats; write them past Remember's check
	text := "We deploy the api with blue-green on Fridays."
	if _, err := m.Vector.AddMany([]string{text, text, text, "deploy freeze starts in december"}, "old", ""); err != nil {
		t.Fatal(err)
	}
	res, err := m.Recall("how do we deploy the api", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.VectorHits) != 2 || res.VectorHits[0].Text == res.VectorHits[1].Text {
		t.Fatalf("got %d hits, copies not collapsed: %+v", len(res.VectorHits), res.VectorHits)
	}
}

func TestRecallTextShowsWholeMemoryWithIDDateSource(t *testing.T) {
	m, err := Open(t.TempDir(), Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	long := "Le déploiement de l'API se fait le vendredi. " + strings.Repeat("Ça marche très bien, éé. ", 12) + "FIN"
	if _, err := m.Remember(long, "laptop"); err != nil {
		t.Fatal(err)
	}
	res, err := m.Recall("déploiement API vendredi", 1)
	if err != nil {
		t.Fatal(err)
	}
	text := res.AsText()
	if !utf8.ValidString(text) || !strings.Contains(text, "FIN") || !strings.Contains(text, "- #1 (") ||
		!strings.Contains(text, time.Now().Format("2006-01-02")+", laptop)") {
		t.Fatalf("recall text: %q", text)
	}
}
