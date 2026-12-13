package wiki

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPagePathRefusesEscapes(t *testing.T) {
	root := t.TempDir()
	s, err := Open(filepath.Join(root, "wiki"), "test")
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "secret.md")
	if err := os.WriteFile(outside, []byte("---\ntitle: secret\n---\nOTHER TENANT"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := []struct{ cat, slug string }{
		{"entities", "../../secret"},
		{"entities", "../entities/x"},
		{"entities", ".."},
		{"entities", "."},
		{"entities", ".hidden"},
		{"entities", `..\secret`},
		{"entities", "/etc/passwd"},
		{"entities", "a/b"},
		{"entities", "x\x00y"},
		{"entities", ""},
		{"..", "secret"},
		{"../..", "secret"},
		{"", "secret"},
		{"elsewhere", "secret"},
	}
	for _, b := range bad {
		if _, found, err := s.ReadPage(b.cat, b.slug); found || !errors.Is(err, ErrBadPath) {
			t.Errorf("ReadPage(%q, %q) = found %v, err %v; want ErrBadPath", b.cat, b.slug, found, err)
		}
		if err := s.DeletePage(b.cat, b.slug, ""); !errors.Is(err, ErrBadPath) {
			t.Errorf("DeletePage(%q, %q) err = %v; want ErrBadPath", b.cat, b.slug, err)
		}
		if err := s.UpdateFrontmatter(b.cat, b.slug, map[string]string{"confidence": "high"}, nil); !errors.Is(err, ErrBadPath) {
			t.Errorf("UpdateFrontmatter(%q, %q) err = %v; want ErrBadPath", b.cat, b.slug, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file was touched: %v", err)
	}

	// ordinary pages, including Obsidian-style names, still work
	if _, err := s.WritePage("CI flakes", "body", "concepts", nil, "test"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.ReadPage("concepts", "ci-flakes"); !found || err != nil {
		t.Fatalf("normal page: found %v err %v", found, err)
	}
	if err := os.WriteFile(filepath.Join(s.Path, "entities", "Jane Doe.md"), []byte("---\ntitle: Jane\n---\nhi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, found, err := s.ReadPage("entities", "Jane Doe"); !found || err != nil {
		t.Fatalf("vault-style page: found %v err %v", found, err)
	}
}
