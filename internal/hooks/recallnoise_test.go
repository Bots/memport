package hooks

import (
	"strings"
	"testing"
)

// Prompts from a real session (2026-12-16/17) and whether recall should
// run on them at all.
func TestIsAcknowledgement(t *testing.T) {
	for _, p := range []string{"k done", "Saved it", "Yes, do that", "It worked", "i did", "Replaced it",
		"Keep it for now", "ok", "yes", "thanks!", "sounds good", "Yes, go ahead"} {
		if !IsAcknowledgement(p) {
			t.Errorf("%q: want acknowledgement", p)
		}
	}
	for _, p := range []string{"on the pi?", "Yes, prune them", "Merge and deploy", "Push and open PR",
		"how big are my balls?", "deploy", "yes?", "ok keep improving. Test and improve",
		"yes yes yes yes yes yes yes"} {
		if IsAcknowledgement(p) {
			t.Errorf("%q: should still recall", p)
		}
	}
}

func TestRecallSkipsOwnSession(t *testing.T) {
	m := newMem(t)
	if _, err := Capture(m, Turn("what port does the staging dashboard use", "Port 8443, behind the VPN."), "hook:claude-code:old"); err != nil {
		t.Fatal(err)
	}
	if _, err := Capture(m, Turn("staging dashboard port again", "Still port 8443 on the staging dashboard."), "hook:claude-code:now"); err != nil {
		t.Fatal(err)
	}
	all, err := RecallContext(m, "staging dashboard port", 5, DefaultMinScore)
	if err != nil || !strings.Contains(all, "Still port 8443") {
		t.Fatalf("without skipping, this session's turn should be found: %q %v", all, err)
	}
	out, err := RecallContextSkipping(m, "staging dashboard port", 5, DefaultMinScore, "hook:claude-code:now")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Still port 8443") {
		t.Errorf("own session recalled:\n%s", out)
	}
	if !strings.Contains(out, "Port 8443, behind the VPN") {
		t.Errorf("earlier session's memory lost:\n%s", out)
	}
	if out, _ := RecallContextSkipping(m, "Saved it", 5, DefaultMinScore, ""); out != "" {
		t.Errorf("acknowledgement recalled: %q", out)
	}
}

func TestWikiNeedsAStrongLineToBePushed(t *testing.T) {
	m := newMem(t)
	write := func(title, body, cat string, tags []string) {
		t.Helper()
		if _, err := m.Wiki.WritePage(title, body, cat, tags, "test"); err != nil {
			t.Fatal(err)
		}
	}
	write("User", "Builds a penetration testing console.\nLikes neovim.\nWants to improve his Go.", "entities", []string{"confirmed"})
	write("Self hosted infra", "Forgejo runs on the pi in the closet.", "entities", []string{"confirmed"})
	write("User ok lets test it", "User: ok lets test the improving parser", "queries", []string{"auto-filed"})
	write("Deploy notes", "Deploys go through the staging box first, then prod.", "concepts", []string{"confirmed"})

	// one shared word somewhere is not enough to push a page unasked
	out, _ := RecallContext(m, "keep improving, test and improve", 5, DefaultMinScore)
	if strings.Contains(out, "entities/user") {
		t.Errorf("page matched on one word was pushed:\n%s", out)
	}
	// an unreviewed captured turn filed as a note stays out
	if strings.Contains(out, "queries/") {
		t.Errorf("auto-filed query page was pushed:\n%s", out)
	}
	// a one-word question still finds the page with that word
	if out, _ := RecallContext(m, "on the pi?", 5, DefaultMinScore); !strings.Contains(out, "self-hosted-infra") {
		t.Errorf("one-word question lost its page:\n%s", out)
	}
	// and a line with two of the words goes in
	if out, _ := RecallContext(m, "how do deploys reach prod", 5, DefaultMinScore); !strings.Contains(out, "concepts/deploy-notes") {
		t.Errorf("strong match left out:\n%s", out)
	}
	// explicit recall still lists them all
	res, _ := m.Recall("ok lets test it", 5)
	if !strings.Contains(res.AsText(), "user-ok-lets-test-it") {
		t.Errorf("explicit recall should still find the query page:\n%s", res.AsText())
	}
}
