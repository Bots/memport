package distill

import (
	"database/sql"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/memory"
)

func openStore(t *testing.T) (*memory.PortableMemory, string) {
	t.Helper()
	root := t.TempDir()
	m, err := memory.Open(root, memory.Options{Embedder: embeddings.NewHashEmbedder()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m, root
}

func backdate(t *testing.T, root, source string, ago time.Duration) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(root, "vectors.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ts := float64(time.Now().Add(-ago).UnixNano()) / 1e9
	if _, err := db.Exec(`UPDATE chunks SET created = ? WHERE source = ?`, ts, source); err != nil {
		t.Fatal(err)
	}
}

func TestPendingPicksSettledSessionsOnly(t *testing.T) {
	m, root := openStore(t)
	for _, x := range []struct{ text, src string }{
		{"User: where is staging?\n\nAssistant: Falkenstein, on two nodes.", "hook:claude-code:old"},
		{"user: x\nassistant: archive of the same turns", "hook:claude-code:old:pre-compact"},
		{"User: which node version?\n\nAssistant: Node 22 since the upgrade.", "hermes:busy"},
		{"Staging is in Falkenstein.", "cli"},
	} {
		if _, err := m.Remember(x.text, x.src); err != nil {
			t.Fatal(err)
		}
	}
	backdate(t, root, "hook:claude-code:old", 5*time.Hour)
	backdate(t, root, "hook:claude-code:old:pre-compact", 5*time.Hour)

	got, err := Pending(m, map[string]int64{}, 2*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Source != "hook:claude-code:old" || len(got[0].Turns) != 1 {
		t.Fatalf("want only the settled session, without its archive: %+v", got)
	}
	got, _ = Pending(m, map[string]int64{"hook:claude-code:old": got[0].Turns[0].ID}, 2*time.Hour, time.Now())
	if len(got) != 0 {
		t.Fatalf("a distilled session came back: %+v", got)
	}
}

func TestParseKeepsOnlyFactLines(t *testing.T) {
	got := Parse("Here are the facts:\n- Staging for acme runs in Falkenstein on two nodes.\n* The billing service uses Postgres 16.\n- ok\n- Staging for acme runs in Falkenstein on two nodes.\nNONE")
	want := []string{"Staging for acme runs in Falkenstein on two nodes.", "The billing service uses Postgres 16."}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
	if Parse("NONE") != nil {
		t.Fatal("NONE is no facts")
	}
}

func TestRunStoresDatedFactsAndPassesThemOn(t *testing.T) {
	m, root := openStore(t)
	src := "hook:claude-code:s1"
	if _, err := m.Remember("User: where do disk alerts go?\n\nAssistant: Disk alerts page through Opsgenie into #ops-alerts.", src); err != nil {
		t.Fatal(err)
	}
	backdate(t, root, src, 72*time.Hour)
	sessions, err := Pending(m, map[string]int64{}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	fake := func(p string) (string, error) {
		prompts = append(prompts, p)
		return "- Disk usage alerts for the ops box page through Opsgenie into #ops-alerts.\n", nil
	}

	done := map[string]int64{}
	rep, err := Run(m, sessions, fake, true, io.Discard, done)
	if err != nil {
		t.Fatal(err)
	}
	if facts, _ := m.Recent(10, Prefix); rep.Found != 1 || len(facts) != 0 || len(done) != 0 {
		t.Fatalf("dry run stored something: %+v %v %v", rep, facts, done)
	}

	rep, err = Run(m, sessions, fake, false, io.Discard, done)
	if err != nil {
		t.Fatal(err)
	}
	facts, _ := m.Recent(10, Prefix)
	if rep.Stored != 1 || len(facts) != 1 || facts[0].Source != FactSource(src) {
		t.Fatalf("want one stored fact: %+v %+v", rep, facts)
	}
	if age := time.Since(facts[0].Created); age < 71*time.Hour {
		t.Errorf("fact should be dated at its turn, is %v old", age)
	}
	if done[src] != sessions[0].Turns[0].ID {
		t.Errorf("progress not recorded: %v", done)
	}
	if !strings.Contains(prompts[0], "Opsgenie") || strings.Contains(prompts[0], "Already kept") {
		t.Errorf("first prompt should carry the turn and no known facts:\n%s", prompts[0])
	}

	// later turns of the same session see the facts already kept
	if _, err := m.Remember("User: and cpu alerts?\n\nAssistant: CPU alerts only post to Slack.", src); err != nil {
		t.Fatal(err)
	}
	backdate(t, root, src, 72*time.Hour)
	sessions, _ = Pending(m, done, time.Hour, time.Now())
	if len(sessions) != 1 || len(sessions[0].Turns) != 1 {
		t.Fatalf("want just the new turn: %+v", sessions)
	}
	if _, err := Run(m, sessions, fake, false, io.Discard, done); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompts[2], "Already kept") || !strings.Contains(prompts[2], "Opsgenie into #ops-alerts") {
		t.Errorf("known facts not passed on:\n%s", prompts[2])
	}
	if facts, _ := m.Recent(10, Prefix); len(facts) != 1 {
		t.Errorf("the same fact again must not be stored twice: %d", len(facts))
	}
}

func TestBatchesSplitLongSessions(t *testing.T) {
	m, _ := openStore(t)
	for i := 0; i < 40; i++ {
		if _, err := m.Remember(fmt.Sprintf("User: q%d\n\nAssistant: %s", i, strings.Repeat("word ", 150)), "hermes:long"); err != nil {
			t.Fatal(err)
		}
	}
	turns, _ := m.Recent(100, "hermes:long")
	b := Batches(turns)
	total := 0
	for _, x := range b {
		size := 0
		for _, h := range x {
			size += len(h.Text)
		}
		if size > batchChars {
			t.Errorf("batch of %d chars", size)
		}
		total += len(x)
	}
	if len(b) < 2 || total != len(turns) {
		t.Fatalf("%d batches holding %d of %d turns", len(b), total, len(turns))
	}
}
