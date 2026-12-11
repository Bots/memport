package memory

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Bots/memport/internal/embeddings"
)

func TestWikiPathOverridePointsAtExistingDirectory(t *testing.T) {
	root := t.TempDir()
	vault := t.TempDir() // simulates an existing Obsidian vault

	m, err := Open(root, Options{
		Embedder: embeddings.NewHashEmbedder(),
		WikiPath: vault,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	// facts.db / vectors.db still live under the normal root...
	if _, err := os.Stat(filepath.Join(root, "facts.db")); err != nil {
		t.Fatalf("expected facts.db under root, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "vectors.db")); err != nil {
		t.Fatalf("expected vectors.db under root, got: %v", err)
	}
	// ...but there is no wiki/ subdirectory created under root.
	if _, err := os.Stat(filepath.Join(root, "wiki")); !os.IsNotExist(err) {
		t.Fatalf("expected no wiki/ under root when WikiPath is set, stat err: %v", err)
	}

	// wiki files land directly in the vault directory instead.
	if _, err := os.Stat(filepath.Join(vault, "SCHEMA.md")); err != nil {
		t.Fatalf("expected SCHEMA.md written into the vault dir, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(vault, "index.md")); err != nil {
		t.Fatalf("expected index.md written into the vault dir, got: %v", err)
	}
}

func TestWikiPathOverrideReusesExistingSchemaNonDestructively(t *testing.T) {
	root := t.TempDir()
	vault := t.TempDir()

	// Simulate a pre-existing Karpathy-convention vault with its own
	// schema already in place.
	preExisting := "# Wiki Schema\n\n## Domain\nsome pre-existing vault, not memport's default\n"
	if err := os.WriteFile(filepath.Join(vault, "SCHEMA.md"), []byte(preExisting), 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := Open(root, Options{
		Embedder: embeddings.NewHashEmbedder(),
		WikiPath: vault,
		Domain:   "this should NOT overwrite the existing schema",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	got, err := os.ReadFile(filepath.Join(vault, "SCHEMA.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != preExisting {
		t.Fatalf("existing SCHEMA.md was overwritten, got:\n%s", got)
	}
}
