package hooks

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestWikiTrustInRecall(t *testing.T) {
	m := newMem(t)
	daysAgo := func(n int) string { return time.Now().AddDate(0, 0, -n).Format("2006-01-02") }
	page := func(title, body string, tags []string, created string) {
		t.Helper()
		path, err := m.Wiki.WritePageMeta(title, body, "concepts", tags, "test", map[string]string{"confidence": "low"})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		today := "created: " + time.Now().Format("2006-01-02")
		if !strings.Contains(string(raw), today) {
			t.Fatalf("no %q in %s", today, raw)
		}
		if err := os.WriteFile(path, []byte(strings.Replace(string(raw), today, "created: "+created, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	page("Fresh guess", "zebra deploy notes: fresh draft", []string{"auto-filed"}, daysAgo(3))
	page("Stale guess", "zebra deploy notes: stale draft", []string{"auto-filed"}, daysAgo(30))
	page("Checked page", "zebra deploy notes: confirmed", []string{"human-confirmed"}, daysAgo(60))

	out, err := RecallContext(m, "zebra deploy notes", 5, DefaultMinScore)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "fresh-guess (unreviewed, 3 days old, low confidence)") {
		t.Errorf("fresh unreviewed page should be shown with its label:\n%s", out)
	}
	if strings.Contains(out, "stale-guess") {
		t.Errorf("page unreviewed for 30 days should be left out of automatic recall:\n%s", out)
	}
	if !strings.Contains(out, "checked-page (human-confirmed)") {
		t.Errorf("confirmed page should be shown however old:\n%s", out)
	}

	// explicit recall still finds the stale page, labelled
	res, err := m.Recall("zebra deploy notes", 5)
	if err != nil {
		t.Fatal(err)
	}
	if text := res.AsText(); !strings.Contains(text, "stale-guess] (unreviewed, 30 days old, low confidence)") {
		t.Errorf("explicit recall should keep and label the stale page:\n%s", text)
	}
}
