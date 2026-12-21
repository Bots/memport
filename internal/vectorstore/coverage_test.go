package vectorstore

import (
	"math"
	"testing"
)

// coverage skips memories it can tell share no word with the question;
// it must still agree with bm25, which looks at all of them.
func TestCoverageMatchesBM25(t *testing.T) {
	docs := []string{
		"The slow queries were fixed with an index.",
		"Backups run nightly; a query plan is in the wiki.",
		"INC-4471: expired TLS certificate",
		"Deploys go out on Tuesdays", "", "Café opens at 7:30", "nothing in common here",
	}
	for _, q := range []string{"which query is slow", "queries", "INC-4471", "when do we deploy", "CAFÉ opening", "the of and", "", "zebra", "by y"} {
		_, want := bm25(q, docs)
		got := coverage(q, docs)
		for i := range docs {
			if math.Abs(got[i]-want[i]) > 1e-9 {
				t.Errorf("%q on %q: got %.4f, bm25 says %.4f", q, docs[i], got[i], want[i])
			}
		}
	}
}

// Sharing few of the question's words, a memory has to stand further
// clear of the crowd to be injected.
func TestRelevantAsksMoreOfLowCover(t *testing.T) {
	h := Hit{Score: 0.6, Lift: 0.2, Gap: 0.10, Cover: 0.5}
	if !h.Relevant(0.6, 0.25) {
		t.Error("shares the question's words and clears the crowd: should be relevant")
	}
	h.Cover = 0.1
	if h.Relevant(0.6, 0.25) {
		t.Error("shares few words and barely clears the crowd: should not be relevant")
	}
	h.Gap = 0.2
	if !h.Relevant(0.6, 0.25) {
		t.Error("stands well clear of the crowd: should be relevant without shared words")
	}
}
