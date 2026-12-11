package memory

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Bots/memport/internal/curator"
)

// fakeOllama returns a test server whose /api/generate always answers
// with the given raw decision text, regardless of the prompt -- these
// tests are about Curate's orchestration (does it apply what the
// model says), not about prompting a real model well. Uses the real
// labeled-line format the prompt actually asks for (see
// curator.BuildPrompt), not JSON -- JSON is only a fallback path,
// covered directly in the curator package's own tests.
func fakeOllama(t *testing.T, response string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"response": response})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func longNote(topic string) string {
	s := ""
	for i := 0; i < 20; i++ {
		s += "this is a long narrative note about " + topic + ". "
	}
	return s
}

func TestCurateDryRunLeavesPageUntouched(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember(longNote("the deploy pipeline"), "", ""); err != nil {
		t.Fatal(err)
	}
	before, err := m.Review()
	if err != nil || len(before) != 1 {
		t.Fatalf("expected 1 unreviewed page, got %+v err=%v", before, err)
	}

	srv := fakeOllama(t, "ACTION: discard\nMERGE_INTO:\nREASONING: not useful")
	chat := curator.NewChatClient(srv.URL, "fake-model")

	outcomes, err := m.Curate(chat, true /* dryRun */)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || outcomes[0].Action != "discard" {
		t.Fatalf("unexpected outcomes: %+v", outcomes)
	}

	after, err := m.Review()
	if err != nil || len(after) != 1 {
		t.Fatalf("dry run should not have removed the page, got %+v err=%v", after, err)
	}
}

func TestCuratePromoteBumpsConfidenceToMedium(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember(longNote("neovim configuration"), "", ""); err != nil {
		t.Fatal(err)
	}
	pending, err := m.Review()
	if err != nil || len(pending) != 1 {
		t.Fatalf("setup: expected 1 unreviewed page, got %+v err=%v", pending, err)
	}
	page := pending[0]

	srv := fakeOllama(t, "ACTION: promote\nMERGE_INTO:\nREASONING: substantial and standalone")
	chat := curator.NewChatClient(srv.URL, "fake-model")

	outcomes, err := m.Curate(chat, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || outcomes[0].Action != "promote" || outcomes[0].ApplyErr != "" {
		t.Fatalf("unexpected outcome: %+v", outcomes[0])
	}

	fm, found, err := m.Wiki.ReadFrontmatter(page.Category, page.Slug)
	if err != nil || !found {
		t.Fatalf("expected page to still exist, found=%v err=%v", found, err)
	}
	if fm.Fields["confidence"] != "medium" {
		t.Fatalf("confidence = %q, want medium (never high from an agent review)", fm.Fields["confidence"])
	}

	remaining, err := m.Review()
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 0 {
		t.Fatalf("promoted page should drop off the unreviewed list, got %+v", remaining)
	}
}

func TestCurateDiscardDeletesPage(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember(longNote("a passing comment nobody needs again"), "", ""); err != nil {
		t.Fatal(err)
	}
	pending, err := m.Review()
	if err != nil || len(pending) != 1 {
		t.Fatalf("setup failed: %+v %v", pending, err)
	}
	page := pending[0]

	srv := fakeOllama(t, "ACTION: discard\nMERGE_INTO:\nREASONING: trivial, not worth keeping")
	chat := curator.NewChatClient(srv.URL, "fake-model")

	if _, err := m.Curate(chat, false); err != nil {
		t.Fatal(err)
	}

	if _, found, err := m.Wiki.ReadFrontmatter(page.Category, page.Slug); err != nil || found {
		t.Fatalf("expected page deleted, found=%v err=%v", found, err)
	}
}

func TestCurateMergeAppendsIntoTargetAndDeletesDraft(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Wiki.WritePageMeta("Neovim Setup", "existing neovim config notes",
		"concepts", []string{"editor"}, "manual", map[string]string{"confidence": "high"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember(longNote("more neovim configuration details worth folding in"), "", ""); err != nil {
		t.Fatal(err)
	}
	pending, err := m.Review()
	if err != nil || len(pending) != 1 {
		t.Fatalf("setup failed: %+v %v", pending, err)
	}
	draft := pending[0]

	srv := fakeOllama(t, "ACTION: merge\nMERGE_INTO: neovim-setup\nREASONING: duplicates the existing page")
	chat := curator.NewChatClient(srv.URL, "fake-model")

	outcomes, err := m.Curate(chat, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || outcomes[0].Action != "merge" || outcomes[0].ApplyErr != "" {
		t.Fatalf("unexpected outcome: %+v", outcomes[0])
	}

	if _, found, err := m.Wiki.ReadFrontmatter(draft.Category, draft.Slug); err != nil || found {
		t.Fatalf("draft should be deleted after merge, found=%v err=%v", found, err)
	}
	targetFM, found, err := m.Wiki.ReadFrontmatter("concepts", "neovim-setup")
	if err != nil || !found {
		t.Fatalf("target page should still exist, found=%v err=%v", found, err)
	}
	if targetFM.Fields["confidence"] != "high" {
		t.Fatalf("merging a draft in should not change the target's own confidence, got %q", targetFM.Fields["confidence"])
	}
}

func TestCurateUnparseableModelOutputKeepsPageFlagged(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember(longNote("something ambiguous"), "", ""); err != nil {
		t.Fatal(err)
	}

	srv := fakeOllama(t, `I'm not sure what to do here, sorry!`)
	chat := curator.NewChatClient(srv.URL, "fake-model")

	outcomes, err := m.Curate(chat, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 1 || outcomes[0].Action != "keep" {
		t.Fatalf("expected a 'keep' fallback outcome, got %+v", outcomes)
	}

	remaining, err := m.Review()
	if err != nil || len(remaining) != 1 {
		t.Fatalf("page should remain unreviewed, got %+v err=%v", remaining, err)
	}
}

func TestConfirmReachesHighConfidenceAndStripsAgentTags(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember(longNote("something worth confirming by hand"), "", ""); err != nil {
		t.Fatal(err)
	}
	pending, err := m.Review()
	if err != nil || len(pending) != 1 {
		t.Fatalf("setup failed: %+v %v", pending, err)
	}
	page := pending[0]

	srv := fakeOllama(t, "ACTION: promote\nMERGE_INTO:\nREASONING: looks solid")
	chat := curator.NewChatClient(srv.URL, "fake-model")
	if _, err := m.Curate(chat, false); err != nil {
		t.Fatal(err)
	}

	if err := m.Confirm(page.Category, page.Slug); err != nil {
		t.Fatal(err)
	}

	fm, found, err := m.Wiki.ReadFrontmatter(page.Category, page.Slug)
	if err != nil || !found {
		t.Fatalf("expected page to exist, found=%v err=%v", found, err)
	}
	if fm.Fields["confidence"] != "high" {
		t.Fatalf("confidence = %q, want high after human Confirm", fm.Fields["confidence"])
	}
	for _, bad := range []string{"auto-filed", "agent-reviewed"} {
		for _, tag := range fm.Tags {
			if tag == bad {
				t.Fatalf("expected %q tag to be stripped after Confirm, got %v", bad, fm.Tags)
			}
		}
	}
	hasHuman := false
	for _, tag := range fm.Tags {
		if tag == "human-confirmed" {
			hasHuman = true
		}
	}
	if !hasHuman {
		t.Fatalf("expected human-confirmed tag, got %v", fm.Tags)
	}
}
