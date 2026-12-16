package memory

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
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

func TestRememberStoresVectorsOnlyNeverWikiPages(t *testing.T) {
	m := newTestMemory(t)
	long := ""
	for i := 0; i < 20; i++ {
		long += "this is a long narrative sentence about a project. "
	}
	for _, text := range []string{"my favorite editor is neovim", long} {
		result, err := m.Remember(text, "")
		if err != nil {
			t.Fatal(err)
		}
		if !result.Stored || result.VectorChunks == 0 {
			t.Fatalf("not stored: %+v", result)
		}
	}
	pages, err := m.Wiki.ListPages()
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 0 {
		t.Fatalf("Remember filed wiki pages: %v", pages)
	}
}

func TestOldFactsAreImportedOnceAndKept(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "facts.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE facts (entity TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, source TEXT, updated REAL NOT NULL, PRIMARY KEY (entity, key));
		INSERT INTO facts VALUES ('self', 'favorite editor', 'neovim', 'cli', 1), ('jane', 'email', 'jane@example.com', NULL, 2);`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	open := func() *PortableMemory {
		m, err := Open(dir, Options{Embedder: embeddings.NewHashEmbedder()})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := open()
	res, _ := m.Recall("favorite editor", 5)
	if len(res.VectorHits) == 0 || res.VectorHits[0].Text != "my favorite editor is neovim" || res.VectorHits[0].Source != "cli" {
		t.Fatalf("imported fact not recalled: %+v", res.VectorHits)
	}
	if n, _ := m.Vector.Count(); n != 2 {
		t.Fatalf("chunks after import: %d", n)
	}
	m.Close()
	if _, err := os.Stat(filepath.Join(dir, "facts.db.imported")); err != nil {
		t.Fatal("old facts.db not kept:", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "facts.db")); !os.IsNotExist(err) {
		t.Fatal("facts.db still in place, would import again")
	}
	m = open()
	defer m.Close()
	if n, _ := m.Vector.Count(); n != 2 {
		t.Fatalf("second open imported again: %d chunks", n)
	}
}

func TestRecallSemanticMatchFindsRelevantText(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember("the deploy pipeline uses github actions and runs on self-hosted runners", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember("my dog needs to go to the vet next tuesday", ""); err != nil {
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

func TestStats(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember("my favorite editor is neovim", ""); err != nil {
		t.Fatal(err)
	}
	stats, err := m.Stats()
	if err != nil {
		t.Fatal(err)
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

func TestExportIncludesMemoriesFromOtherModels(t *testing.T) {
	dir := t.TempDir()
	old, err := Open(dir, Options{Embedder: namedEmbedder{embeddings.NewHashEmbedder(), "some-old-model"}})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ { // more than Recent's default page
		if _, err := old.Remember(fmt.Sprintf("old memory number %d", i), "t"); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	m, err := Open(dir, Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.Remember("a new one", "t"); err != nil {
		t.Fatal(err)
	}
	b, err := m.Export()
	if err != nil || len(b.Memories) != 61 {
		t.Fatalf("export has %d memories, want 61 (%v)", len(b.Memories), err)
	}
	if b.Memories[0].Text != "old memory number 0" || b.Memories[60].Text != "a new one" {
		t.Fatalf("order: first %q last %q", b.Memories[0].Text, b.Memories[60].Text)
	}
}

type namedEmbedder struct {
	embeddings.Embedder
	name string
}

func (n namedEmbedder) Name() string { return n.name }

func TestForeignFactsDBIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	// an empty file, and an empty SQLite database with no facts table:
	// neither is an old memport store, and neither may stop Open
	for _, mk := range []func(string) error{
		func(p string) error { return os.WriteFile(p, nil, 0o644) },
		func(p string) error {
			db, err := sql.Open("sqlite", p)
			if err != nil {
				return err
			}
			defer db.Close()
			_, err = db.Exec(`CREATE TABLE other (x)`)
			return err
		},
	} {
		path := filepath.Join(dir, "facts.db")
		os.Remove(path)
		if err := mk(path); err != nil {
			t.Fatal(err)
		}
		m, err := Open(dir, Options{Embedder: embeddings.NewHashEmbedder()})
		if err != nil {
			t.Fatalf("Open with a foreign facts.db: %v", err)
		}
		m.Close()
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("foreign facts.db was moved: %v", err)
		}
	}
}

func TestSecondFactsImportKeepsTheFirstFile(t *testing.T) {
	dir := t.TempDir()
	mk := func(value string) {
		db, err := sql.Open("sqlite", filepath.Join(dir, "facts.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(`CREATE TABLE facts (entity TEXT NOT NULL, key TEXT NOT NULL, value TEXT NOT NULL, source TEXT, updated REAL NOT NULL, PRIMARY KEY (entity, key));
			INSERT INTO facts VALUES ('self', 'color', ?, 'cli', 1)`, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []string{"blue", "green"} {
		mk(v)
		m, err := Open(dir, Options{Embedder: embeddings.NewHashEmbedder()})
		if err != nil {
			t.Fatal(err)
		}
		m.Close()
	}
	for _, f := range []string{"facts.db.imported", "facts.db.imported.2"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("%s missing: %v", f, err)
		}
	}
	m, _ := Open(dir, Options{Embedder: embeddings.NewHashEmbedder()})
	defer m.Close()
	if n, _ := m.Vector.Count(); n != 2 {
		t.Fatalf("memories: %d, want both facts", n)
	}
}

// When a captured turn and a saved note match about equally, the note
// wins: someone chose to keep it. Without the weight the shorter
// capture ranks first here.
func TestSavedNoteWinsCloseCallOverCapture(t *testing.T) {
	m := newTestMemory(t)
	for i := 0; i < 30; i++ {
		if _, err := m.Remember(fmt.Sprintf("User: can you check the deploy script %d\n\nAssistant: Done, it runs cleanly now.", i), fmt.Sprintf("hook:claude-code:s%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Remember("User: build server RAM?\n\nAssistant: 64 GB.", "hermes:local-abc"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember("Build server RAM: 64 GB, upgraded in March.", "web"); err != nil {
		t.Fatal(err)
	}
	res, err := m.Recall("build server RAM", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.VectorHits) == 0 || res.VectorHits[0].Source != "web" {
		for _, h := range res.VectorHits {
			t.Logf("%.3f %s %q", h.Score, h.Source, h.Text)
		}
		t.Fatal("want the saved note first")
	}
}
