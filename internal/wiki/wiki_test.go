package wiki

import (
	"strings"
	"testing"
	"time"
)

func TestWritePageMetaAndFrontmatterRoundtrip(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	meta := map[string]string{"confidence": "low"}
	path, err := s.WritePageMeta("A draft note", "some body text", "queries", []string{"auto-filed"}, "unit-test", meta)
	if err != nil {
		t.Fatalf("WritePageMeta: %v", err)
	}
	if path == "" {
		t.Fatal("expected non-empty path")
	}

	fm, found, err := s.ReadFrontmatter("queries", "a-draft-note")
	if err != nil {
		t.Fatalf("ReadFrontmatter: %v", err)
	}
	if !found {
		t.Fatal("expected page to be found")
	}
	if fm.Fields["confidence"] != "low" {
		t.Fatalf("confidence = %q, want low", fm.Fields["confidence"])
	}
	if !hasTag(fm.Tags, "auto-filed") {
		t.Fatalf("expected auto-filed tag, got %v", fm.Tags)
	}
	if !strings.Contains(fm.Body, "some body text") {
		t.Fatalf("body missing content: %q", fm.Body)
	}
}

func TestListUnreviewedOnlyReturnsAutoFiled(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.WritePageMeta("Auto filed one", "body", "queries", []string{"auto-filed"}, "src", map[string]string{"confidence": "low"}); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := s.WritePageMeta("Human written one", "body", "concepts", []string{"human-confirmed"}, "src", map[string]string{"confidence": "high"}); err != nil {
		t.Fatalf("write: %v", err)
	}

	unreviewed, err := s.ListUnreviewed()
	if err != nil {
		t.Fatalf("ListUnreviewed: %v", err)
	}
	if len(unreviewed) != 1 {
		t.Fatalf("got %d unreviewed, want 1: %+v", len(unreviewed), unreviewed)
	}
	if unreviewed[0].Slug != "auto-filed-one" {
		t.Fatalf("unexpected slug: %s", unreviewed[0].Slug)
	}
	if unreviewed[0].Confidence != "low" {
		t.Fatalf("confidence = %q, want low", unreviewed[0].Confidence)
	}
}

func TestUpdateFrontmatterPromotesConfidenceAndTags(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.WritePageMeta("Draft", "body text", "queries", []string{"auto-filed"}, "src", map[string]string{"confidence": "low"}); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := s.UpdateFrontmatter("queries", "draft", map[string]string{"confidence": "medium"}, []string{"agent-reviewed"}); err != nil {
		t.Fatalf("UpdateFrontmatter: %v", err)
	}

	fm, found, err := s.ReadFrontmatter("queries", "draft")
	if err != nil || !found {
		t.Fatalf("ReadFrontmatter: found=%v err=%v", found, err)
	}
	if fm.Fields["confidence"] != "medium" {
		t.Fatalf("confidence = %q, want medium", fm.Fields["confidence"])
	}
	if hasTag(fm.Tags, "auto-filed") {
		t.Fatalf("auto-filed tag should have been replaced, got %v", fm.Tags)
	}
	if !hasTag(fm.Tags, "agent-reviewed") {
		t.Fatalf("expected agent-reviewed tag, got %v", fm.Tags)
	}
	if !strings.Contains(fm.Body, "body text") {
		t.Fatalf("body should survive a frontmatter-only update: %q", fm.Body)
	}

	unreviewed, err := s.ListUnreviewed()
	if err != nil {
		t.Fatalf("ListUnreviewed: %v", err)
	}
	if len(unreviewed) != 0 {
		t.Fatalf("promoted page should no longer be unreviewed, got %+v", unreviewed)
	}
}

func TestAppendBodyMerge(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.WritePageMeta("Target page", "original content", "concepts", nil, "src", nil); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := s.AppendBody("concepts", "target-page", "merged-in content from a draft"); err != nil {
		t.Fatalf("AppendBody: %v", err)
	}
	fm, found, err := s.ReadFrontmatter("concepts", "target-page")
	if err != nil || !found {
		t.Fatalf("ReadFrontmatter: found=%v err=%v", found, err)
	}
	if !strings.Contains(fm.Body, "original content") || !strings.Contains(fm.Body, "merged-in content") {
		t.Fatalf("expected both original and merged content, got: %q", fm.Body)
	}
}

func TestDeletePageRemovesFileAndIndexEntry(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.WritePageMeta("Throwaway", "trivial content", "queries", []string{"auto-filed"}, "src", nil); err != nil {
		t.Fatalf("write: %v", err)
	}
	index, err := s.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	if !strings.Contains(index, "throwaway") {
		t.Fatalf("expected index to list the page before deletion: %q", index)
	}

	if err := s.DeletePage("queries", "throwaway", "too trivial"); err != nil {
		t.Fatalf("DeletePage: %v", err)
	}

	if _, found, err := s.ReadFrontmatter("queries", "throwaway"); err != nil || found {
		t.Fatalf("expected page gone, found=%v err=%v", found, err)
	}
	index, err = s.ReadIndex()
	if err != nil {
		t.Fatalf("ReadIndex: %v", err)
	}
	if strings.Contains(index, "throwaway") {
		t.Fatalf("expected index entry removed, still present: %q", index)
	}
	recent, err := s.RecentLog(5)
	if err != nil {
		t.Fatalf("RecentLog: %v", err)
	}
	found := false
	for _, line := range recent {
		if strings.Contains(line, "discard") && strings.Contains(line, "too trivial") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a discard log entry with the reason, got: %v", recent)
	}
}

func TestDeletePageMissingReturnsError(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := s.DeletePage("queries", "nonexistent", "n/a"); err == nil {
		t.Fatal("expected error deleting a page that doesn't exist")
	}
}

func countHeading(raw, title string) int {
	n := 0
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "# "+title {
			n++
		}
	}
	return n
}

// Regression: rewriting a page (confirm/curate/merge) used to prepend
// a fresh `# Title` to a body that already started with one, so every
// review stacked another heading onto the page.
func TestRewriteKeepsExactlyOneHeading(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.WritePageMeta("Some Page", "body text", "concepts", []string{"auto-filed"}, "src", map[string]string{"confidence": "low"}); err != nil {
		t.Fatalf("write: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := s.UpdateFrontmatter("concepts", "some-page", map[string]string{"confidence": "high"}, []string{"human-confirmed"}); err != nil {
			t.Fatalf("UpdateFrontmatter #%d: %v", i+1, err)
		}
	}
	if err := s.AppendBody("concepts", "some-page", "merged content"); err != nil {
		t.Fatalf("AppendBody: %v", err)
	}
	raw, _, err := s.ReadPage("concepts", "some-page")
	if err != nil {
		t.Fatalf("ReadPage: %v", err)
	}
	if got := countHeading(raw, "Some Page"); got != 1 {
		t.Fatalf("want exactly 1 heading after rewrites, got %d:\n%s", got, raw)
	}
	if !strings.Contains(raw, "body text") || !strings.Contains(raw, "merged content") {
		t.Fatalf("body content lost:\n%s", raw)
	}
}

// A page already damaged by the old bug collapses back to one heading
// the next time it's rewritten.
func TestRewriteHealsDuplicatedHeadings(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.WritePageMeta("Dup", "# Dup\n\n# Dup\n\nreal body", "concepts", nil, "src", nil); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := s.UpdateFrontmatter("concepts", "dup", map[string]string{"confidence": "high"}, nil); err != nil {
		t.Fatalf("UpdateFrontmatter: %v", err)
	}
	raw, _, _ := s.ReadPage("concepts", "dup")
	if got := countHeading(raw, "Dup"); got != 1 {
		t.Fatalf("want 1 heading, got %d:\n%s", got, raw)
	}
	if !strings.Contains(raw, "real body") {
		t.Fatalf("body lost:\n%s", raw)
	}
}

func TestSearchMatchesQueryWords(t *testing.T) {
	s, err := Open(t.TempDir(), "test domain")
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]string{
		"Api repo":     "Go service, deploys from main via CI.\nCI flakes usually mean a race in startup order.",
		"Deploys":      "Staging sits behind Caddy.\nRoll back by redeploying the previous image tag.",
		"Cache warmup": "the cache warmup test is fixed now",
	}
	for title, body := range pages {
		if _, err := s.WritePageMeta(title, body, "concepts", nil, "test", nil); err != nil {
			t.Fatal(err)
		}
	}
	slugs := func(q string) []string {
		t.Helper()
		res, err := s.Search(q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range res {
			out = append(out, r.Slug+": "+r.Line)
		}
		return out
	}

	got := slugs("why does CI keep failing on the api repo?")
	if len(got) != 1 || !strings.HasPrefix(got[0], "api-repo: ") {
		t.Errorf("a question should find the page by its words: %q", got)
	}
	if got := slugs("cache warmup"); len(got) != 1 || !strings.HasPrefix(got[0], "cache-warmup: ") {
		t.Errorf("the exact phrase should still match: %q", got)
	}
	if got := slugs("how do we deploy?"); len(got) != 2 {
		t.Errorf(`"deploy" should match "deploys": want api-repo and deploys, got %q`, got)
	}
	if got := slugs("why is the moon purple"); len(got) != 0 {
		t.Errorf("unrelated words should find nothing: %q", got)
	}
	if got := slugs("staging caddy image"); len(got) != 1 {
		t.Errorf("several words on one page: %q", got)
	}
	if got := slugs("is it in the"); len(got) != 0 {
		t.Errorf("stop words alone should find nothing: %q", got)
	}
}

func TestAgeDaysCountsLocalCalendarDays(t *testing.T) {
	for _, tc := range []struct {
		zone    string
		offset  int // hours east of UTC
		hour    int
		created string
		want    int
	}{
		{"denver-evening", -7, 21, "2026-12-10", 3},
		{"denver-morning", -7, 7, "2026-12-10", 3},
		{"kiritimati-morning", 14, 6, "2026-12-10", 3},
		{"utc-midnight", 0, 0, "2026-12-13", 0},
		{"future", 0, 12, "2026-12-14", -1},
	} {
		loc := time.FixedZone(tc.zone, tc.offset*3600)
		now := time.Date(2026, 12, 13, tc.hour, 30, 0, 0, loc)
		got, ok := AgeDays(tc.created, now)
		if !ok || got != tc.want {
			t.Errorf("%s: AgeDays(%s) = %d, %v; want %d", tc.zone, tc.created, got, ok, tc.want)
		}
	}
	if _, ok := AgeDays("not a date", time.Now()); ok {
		t.Error("a bad date should not parse")
	}
}

func TestSearchCountsWordFormsOnce(t *testing.T) {
	kws := searchKeywords("embed failed: embedded deploys deploy")
	if strings.Join(kws, " ") != "embed failed deploys" {
		t.Fatalf("keywords = %q", kws)
	}
}
