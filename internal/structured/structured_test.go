package structured

import (
	"path/filepath"
	"testing"
)

func TestAllFacts(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "facts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	all, err := s.AllFacts()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 0 {
		t.Fatalf("expected empty store, got %d facts", len(all))
	}

	if err := s.Set("self", "favorite_editor", "neovim", "test"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("project-x", "repo_url", "https://example.com/x", "test"); err != nil {
		t.Fatal(err)
	}

	all, err = s.AllFacts()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 facts across entities, got %d", len(all))
	}
	// ordered by entity, then key: project-x before self
	if all[0].Entity != "project-x" || all[1].Entity != "self" {
		t.Fatalf("unexpected order: %+v", all)
	}
}
