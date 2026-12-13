package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScrubCleansLegacyData(t *testing.T) {
	m := newTestMemory(t)
	token := "ghp_" + strings.Repeat("aB3", 12)
	// written straight to the stores, the way data from before scrub-on-write looks
	id, err := m.Vector.Add("deploy with token "+token+" tonight", "hermes:old", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Vector.Add("nothing secret here at all", "hermes:old", ""); err != nil {
		t.Fatal(err)
	}
	if err := m.Structured.Set("self", "db_url", "postgres://me:hunter2pw@db/app", "cli"); err != nil {
		t.Fatal(err)
	}
	// first line goes into index.md, truncated to 100 chars mid-token
	body := strings.Repeat("x", 80) + " " + token + " and more"
	if _, err := m.Wiki.WritePage("staging notes", body, "concepts", nil, "test"); err != nil {
		t.Fatal(err)
	}

	dry, err := m.Scrub(ScrubOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	tiers := map[string]int{}
	for _, f := range dry.Findings {
		tiers[f.Tier]++
		if strings.Contains(f.Preview, token) || strings.Contains(f.Preview, "hunter2pw") {
			t.Errorf("report repeats a secret: %+v", f)
		}
	}
	if tiers["vector"] != 1 || tiers["fact"] != 1 || tiers["wiki"] < 1 {
		t.Fatalf("dry-run findings by tier = %v (%+v)", tiers, dry.Findings)
	}
	if dry.Backup != "" {
		t.Fatal("dry run made a backup")
	}
	if all, _ := m.Vector.All(); !strings.Contains(all[0].Text, token) {
		t.Fatal("dry run changed data")
	}

	rep, err := m.Scrub(ScrubOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Backup == "" {
		t.Fatal("no backup made")
	}
	for _, f := range []string{"vectors.db", "facts.db"} {
		if _, err := os.Stat(filepath.Join(rep.Backup, f)); err != nil {
			t.Errorf("backup missing %s: %v", f, err)
		}
	}

	all, _ := m.Vector.All()
	for _, c := range all {
		if strings.Contains(c.Text, token) {
			t.Errorf("chunk #%d still has the token", c.ID)
		}
	}
	hits, err := m.Vector.Search("deploy tonight", 5, "")
	if err != nil || len(hits) == 0 || hits[0].ID != id {
		t.Errorf("rewritten chunk not searchable: %+v %v", hits, err)
	}
	if f, _ := m.GetFact("self", "db_url"); f == nil || strings.Contains(f.Value, "hunter2pw") || f.Source != "cli" {
		t.Errorf("fact after scrub: %+v", f)
	}
	files, _ := m.Wiki.Files()
	for _, p := range files {
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), "ghp_aB3") {
			t.Errorf("%s still holds (part of) the token:\n%s", filepath.Base(p), b)
		}
	}

	again, err := m.Scrub(ScrubOptions{DryRun: true})
	if err != nil || len(again.Findings) != 0 {
		t.Errorf("second pass still finds: %+v %v", again.Findings, err)
	}
}

func TestScrubLeavesExternalWikiAlone(t *testing.T) {
	root, vault := t.TempDir(), t.TempDir()
	m, err := Open(root, Options{WikiPath: vault, Embedder: newTestMemory(t).Embedder})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	note := filepath.Join(vault, "concepts", "mine.md")
	orig := "---\ntitle: mine\n---\nmy own note: api_key = abcdef123456\n"
	if err := os.WriteFile(note, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := m.Scrub(ScrubOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Skipped) == 0 {
		t.Error("external wiki finding not reported as skipped")
	}
	if b, _ := os.ReadFile(note); string(b) != orig {
		t.Error("scrub rewrote a note in the external vault without --wiki")
	}
	if _, err := m.Scrub(ScrubOptions{IncludeExternalWiki: true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(note); strings.Contains(string(b), "abcdef123456") {
		t.Error("--wiki didn't scrub the vault note")
	}
}
