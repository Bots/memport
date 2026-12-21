package memory

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/vectorstore"
)

// The recall evaluation: realistic memories, questions about them, and
// the memory each question should find. Run it with
//
//	MEMPORT_EVAL=1 go test ./internal/memory -run TestRecallEval -v
//
// MEMPORT_EVAL_DEBUG=1 also lists what came back for each miss, and
// MEMPORT_EVAL_DUMP=PREFIX writes every query's top five (score, Lift,
// label) and its score spread to PREFIX.<set>.<embedder>.tsv, for tuning
// vectorstore.Relevant.
//
// There are three sets of questions. recall_eval and recall_heldout were
// used to choose vectorstore.Relevant's limits. recall_final was not:
// don't tune on it, or no number says how recall does on new questions.
// (Tuned on recall_eval alone, the hook added 0.12 memories to a
// question without an answer there, and 0.81 on recall_heldout.)
//
// It reports hit@1 (right memory first), hit@5 and MRR for the hash
// fallback, and for Ollama when it's running. Without MEMPORT_EVAL only
// the fallback runs, as a floor that ranking changes mustn't go below.

type evalSet struct {
	Memories []struct {
		Key     string `json:"key"`
		Text    string `json:"text"`
		DaysAgo int    `json:"days_ago"`
		// Source makes a memory a captured turn ("hook:claude-code:…"),
		// each with its own session, so newer-answer ranking and long
		// turns split into pieces are measured too. Default "eval".
		Source string `json:"source"`
	} `json:"memories"`
	Queries []struct {
		Q    string `json:"q"`
		Want string `json:"want"`
	} `json:"queries"`
}

type evalScore struct{ hit1, hit5, mrr, hook, junk, falseInj float64 }

// injected is the hook's filter, so the eval measures what an agent
// would actually be shown.
func injected(h vectorstore.Hit, top float32) bool { return h.Relevant(top, hookMinScore) }

// hookMinScore mirrors hooks.DefaultMinScore (importing hooks here would
// be an import cycle): the automatic recall hook drops hits below it.
const hookMinScore = 0.25

func runEval(t *testing.T, file string, emb embeddings.Embedder, verbose bool) evalScore {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", file+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var set evalSet
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	m, err := Open(root, Options{Embedder: emb})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	byText := map[string]string{}   // a deliberate memory, stored whole
	bySource := map[string]string{} // a captured turn, maybe in pieces
	keyOf := func(h vectorstore.Hit) string {
		if k, ok := bySource[h.Source]; ok {
			return k
		}
		return byText[h.Text]
	}
	// a real store is mostly everyday turns that share words with the
	// facts worth finding; mix those in so ranking is actually tested
	for _, x := range noiseTurns(300) {
		if _, err := m.Remember(x, "noise"); err != nil {
			t.Fatal(err)
		}
	}
	for _, mem := range set.Memories {
		src := mem.Source
		if src == "" {
			src = "eval"
			byText[mem.Text] = mem.Key
		} else {
			bySource[src] = mem.Key
		}
		if _, err := m.Remember(mem.Text, src); err != nil {
			t.Fatal(err)
		}
	}
	// backdate, so recency can be part of ranking
	db, err := sql.Open("sqlite", filepath.Join(root, "vectors.db"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, mem := range set.Memories {
		days := mem.DaysAgo
		if days == 0 {
			days = 30
		}
		ts := float64(now.Add(-time.Duration(days)*24*time.Hour).UnixNano()) / 1e9
		q, arg := `UPDATE chunks SET created = ? WHERE text = ?`, mem.Text
		if mem.Source != "" {
			q, arg = `UPDATE chunks SET created = ? WHERE source = ?`, mem.Source
		}
		if _, err := db.Exec(q, ts, arg); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	var s evalScore
	var misses []string
	var dump *os.File
	if d := os.Getenv("MEMPORT_EVAL_DUMP"); d != "" {
		if dump, err = os.Create(d + "." + file + "." + strings.ReplaceAll(emb.Name(), ":", "_") + ".tsv"); err != nil {
			t.Fatal(err)
		}
		defer dump.Close()
	}
	answerable, unanswerable := 0, 0
	for _, q := range set.Queries {
		res, err := m.Recall(q.Q, 5)
		if err != nil {
			t.Fatal(err)
		}
		top := float32(0)
		if len(res.VectorHits) > 0 {
			top = res.VectorHits[0].Score
		}
		if dump != nil {
			all, err := m.Vector.Search(q.Q, 0, "")
			if err != nil {
				t.Fatal(err)
			}
			sc := []float64{0}
			for _, h := range all {
				sc = append(sc, float64(h.Score))
			}
			sort.Sort(sort.Reverse(sort.Float64Slice(sc)))
			fmt.Fprintf(dump, "#\t%q\t%.4f\t%.4f\t%.4f\t%.4f\t%.4f\n", q.Q, sc[0], sc[min(4, len(sc)-1)], sc[min(19, len(sc)-1)], sc[len(sc)/10], sc[len(sc)/2])
			for i, h := range res.VectorHits {
				label := "other"
				switch {
				case q.Want == "":
					label = "noanswer"
				case keyOf(h) == q.Want:
					label = "right"
				case h.Source == "noise":
					label = "noise"
				}
				fmt.Fprintf(dump, "%q\t%s\t%d\t%.4f\t%.4f\t%.4f\n", q.Q, label, i+1, h.Score, h.Lift, top)
			}
		}
		if q.Want == "" {
			unanswerable++
			for _, h := range res.VectorHits {
				if injected(h, top) {
					s.falseInj++
				}
			}
			continue
		}
		answerable++
		rank := 0
		for i, h := range res.VectorHits {
			if keyOf(h) == q.Want {
				rank = i + 1
				break
			}
		}
		if rank == 1 {
			s.hit1++
		}
		for _, h := range res.VectorHits {
			if h.Source == "noise" && injected(h, top) {
				s.junk++
			}
		}
		if rank > 0 && injected(res.VectorHits[rank-1], top) {
			s.hook++
		}
		if rank > 0 {
			s.hit5++
			s.mrr += 1 / float64(rank)
		}
		if rank != 1 {
			got := "-"
			if len(res.VectorHits) > 0 {
				got = keyOf(res.VectorHits[0])
			}
			misses = append(misses, fmt.Sprintf("  rank %d  %-55q want %-12s got %s", rank, q.Q, q.Want, got))
			if os.Getenv("MEMPORT_EVAL_DEBUG") != "" {
				for _, h := range res.VectorHits {
					text := []rune(strings.Join(strings.Fields(h.Text), " "))
					misses = append(misses, fmt.Sprintf("        %.3f %-12s %s", h.Score, keyOf(h), string(text[:min(90, len(text))])))
				}
			}
		}
	}
	n := float64(answerable)
	s = evalScore{s.hit1 / n, s.hit5 / n, s.mrr / n, s.hook / n, s.junk / n, s.falseInj / float64(unanswerable)}
	t.Logf("%-14s %-24s hit@1 %.2f  hit@5 %.2f  MRR %.3f | hook: finds %.2f  filler/q %.2f  on no-answer/q %.2f  (%d+%d queries)",
		file, emb.Name(), s.hit1, s.hit5, s.mrr, s.hook, s.junk, s.falseInj, answerable, unanswerable)
	if verbose {
		t.Log("not first:\n" + strings.Join(misses, "\n"))
	}
	return s
}

// noiseTurns makes n everyday agent turns from a fixed seed: plausible
// work chatter that mentions staging, deploys, Postgres, tests, the API
// and so on, without stating any of the facts the queries look for.
func noiseTurns(n int) []string {
	asks := []string{
		"can you look at the %s %s", "please refactor the %s %s", "why is the %s %s slow",
		"add a test for the %s %s", "rename the %s %s", "check the logs for the %s %s",
		"the %s %s is failing again", "update the docs for the %s %s", "review my change to the %s %s",
	}
	things := []string{"staging", "billing", "checkout", "search", "admin panel", "mobile", "webhook", "deploy",
		"postgres", "redis", "api", "ci", "backup", "upload", "pricing", "analytics", "on-call", "release", "login", "thumbnail"}
	parts := []string{"handler", "query", "migration", "config", "script", "dashboard", "job", "endpoint", "test", "pipeline"}
	dones := []string{
		"Done: I moved the validation into a helper and the tests pass.",
		"I found a missing index and added it; the query is about four times faster now.",
		"Renamed it and updated the three call sites.",
		"The failure was a typo in the environment name; fixed and re-run.",
		"I added two table-driven tests and one for the error path.",
		"Updated the README section and the inline comments.",
		"Looks good overall; I left two small suggestions on naming.",
		"Nothing in the logs points to it yet; I added more detail to the error message.",
		"I split the function in two so each part is easier to test.",
	}
	seed := uint32(7)
	next := func(k int) int { seed = seed*1664525 + 1013904223; return int(seed>>8) % k }
	out := make([]string, n)
	for i := range out {
		ask := fmt.Sprintf(asks[next(len(asks))], things[next(len(things))], parts[next(len(parts))])
		out[i] = fmt.Sprintf("User: %s (#%d)\n\nAssistant: %s", ask, i, dones[next(len(dones))])
	}
	return out
}

func TestRecallEval(t *testing.T) {
	verbose := os.Getenv("MEMPORT_EVAL") != ""
	s := runEval(t, "recall_eval", embeddings.NewHashEmbedder(), verbose)
	// floors for the fallback (deterministic, so CI can hold them):
	// raise them when ranking gets better, never lower them to pass.
	// falseInj was 0.25 on 8 off-topic questions; 16 near-domain ones
	// ("when does the zendesk contract renew") were added, which word
	// matching can't tell from the memories that share their words.
	if s.hit1 < 0.85 || s.hit5 < 0.90 || s.hook < 0.85 || s.junk > 0.1 || s.falseInj > 0.55 {
		t.Errorf("fallback recall regressed: %+v", s)
	}
	if !verbose {
		return
	}
	sets := []string{"recall_heldout", "recall_final"}
	for _, f := range sets {
		runEval(t, f, embeddings.NewHashEmbedder(), true)
	}
	e, err := embeddings.NewOllamaEmbedder(embeddings.OllamaURLFromEnv(), embeddings.DefaultOllamaModel)
	if err != nil {
		t.Logf("ollama not available: %v", err)
		return
	}
	for _, f := range append([]string{"recall_eval"}, sets...) {
		runEval(t, f, e, true)
	}
}
