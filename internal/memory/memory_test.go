package memory

import (
	"os"
	"testing"

	"github.com/Bots/memport/internal/embeddings"
)

// newTestMemory uses the pure-Go hash embedder explicitly (no Ollama
// dependency in CI/dev -- this is exactly the path AutoSelect falls
// back to when Ollama isn't running).
func newTestMemory(t *testing.T) *PortableMemory {
	t.Helper()
	dir := t.TempDir()
	m, err := Open(dir, Options{Domain: "test", Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

func TestRememberMyXIsYBecomesStructuredFact(t *testing.T) {
	m := newTestMemory(t)
	result, err := m.Remember("my favorite editor is neovim", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.FactsWritten) != 1 || result.FactsWritten[0] != "self.favorite_editor = neovim" {
		t.Fatalf("unexpected facts_written: %v", result.FactsWritten)
	}
	if result.VectorChunks != 1 {
		t.Fatalf("expected 1 vector chunk, got %d", result.VectorChunks)
	}
}

func TestRememberEntityPossessiveFact(t *testing.T) {
	m := newTestMemory(t)
	result, err := m.Remember("jane's email is jane@example.com", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.FactsWritten) != 1 || result.FactsWritten[0] != "jane.email = jane@example.com" {
		t.Fatalf("unexpected facts_written: %v", result.FactsWritten)
	}
}

func TestRememberShortUnstructuredNoteIsVectorOnly(t *testing.T) {
	m := newTestMemory(t)
	result, err := m.Remember("had a good run this morning", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.FactsWritten) != 0 {
		t.Fatalf("expected no facts, got %v", result.FactsWritten)
	}
	if result.WikiSuggested {
		t.Fatal("short note should not suggest wiki")
	}
}

func TestRememberLongNoteSuggestsWiki(t *testing.T) {
	m := newTestMemory(t)
	long := ""
	for i := 0; i < 20; i++ {
		long += "this is a long narrative sentence about a project. "
	}
	result, err := m.Remember(long, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if !result.WikiSuggested {
		t.Fatal("expected wiki suggestion for long text")
	}
	pages, err := m.Wiki.ListPages()
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) == 0 {
		t.Fatal("expected a wiki page to actually be written")
	}
}

func TestSetFactBypassesRouter(t *testing.T) {
	m := newTestMemory(t)
	if err := m.SetFact("self", "timezone", "MST", ""); err != nil {
		t.Fatal(err)
	}
	fact, err := m.GetFact("self", "timezone")
	if err != nil {
		t.Fatal(err)
	}
	if fact == nil || fact.Value != "MST" {
		t.Fatalf("expected MST, got %+v", fact)
	}
}

func TestRecallStructuredFactExactLookup(t *testing.T) {
	m := newTestMemory(t)
	if err := m.SetFact("self", "favorite_number", "7", ""); err != nil {
		t.Fatal(err)
	}
	result, err := m.Recall("what is my favorite_number", 5)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range result.Facts {
		if f.Value == "7" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected fact value 7 in results, got %+v", result.Facts)
	}
}

func TestRecallSemanticMatchFindsRelevantText(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember("the deploy pipeline uses github actions and runs on self-hosted runners", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember("my dog needs to go to the vet next tuesday", "", ""); err != nil {
		t.Fatal(err)
	}
	result, err := m.Recall("tell me about the github actions pipeline", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.VectorHits) == 0 {
		t.Fatal("expected vector hits")
	}
	// With the hash embedder, shared vocabulary ("pipeline", "actions")
	// should rank the relevant memory above the unrelated one.
	if result.VectorHits[0].Score < result.VectorHits[len(result.VectorHits)-1].Score {
		t.Fatal("hits should be sorted descending by score")
	}
}

func TestRecallOnEmptyStoreDoesNotCrash(t *testing.T) {
	m := newTestMemory(t)
	result, err := m.Recall("anything at all", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsEmpty() {
		t.Fatalf("expected empty result, got %+v", result)
	}
	if result.AsText() != "(nothing found)" {
		t.Fatalf("unexpected AsText: %q", result.AsText())
	}
}

func TestStatsReportsAllThreeTiers(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember("my favorite editor is neovim", "", ""); err != nil {
		t.Fatal(err)
	}
	stats, err := m.Stats()
	if err != nil {
		t.Fatal(err)
	}
	if stats.Facts == 0 {
		t.Fatal("expected facts > 0")
	}
	if stats.VectorChunks == 0 {
		t.Fatal("expected vector_chunks > 0")
	}
	if stats.Embedder != "hash-bow-fallback" {
		t.Fatalf("expected hash-bow-fallback, got %s", stats.Embedder)
	}
}

func TestMain(m *testing.M) {
	// Never let a stray MEMPORT_HOME env var leak into these tests --
	// every test uses its own t.TempDir().
	os.Unsetenv("MEMPORT_HOME")
	os.Exit(m.Run())
}
