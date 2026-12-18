package vectorstore

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Bots/memport/internal/embeddings"
)

// An updated answer embeds almost exactly like the one it replaces. It
// must still be stored; only a text adding no new word is a copy.
func TestUpdatedAnswerIsNotANearCopy(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "v.db"), fixedEmbedder{name: "fixed", dim: 4}) // every vector identical
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	old := "User: which node version?\n\nAssistant: The frontend builds on Node 18."
	texts := []string{old, "User: which node version?\n\nAssistant: The frontend builds on Node 22.", old}
	ids, skipped, err := s.AddManyNew(texts, "hook:claude-code:x", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 {
		t.Fatalf("stored %d, want the old and the updated answer", len(ids))
	}
	if _, ok := skipped[2]; !ok {
		t.Errorf("the repeat should be skipped as a copy: %v", skipped)
	}
}

// Asking the same question again marks the later answer as the update,
// even on the hash fallback and with the old one scoring a bit higher.
func TestSameQuestionAskedAgainPutsNewerFirst(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "v.db"), embeddings.NewHashEmbedder())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	hit := func(id int64, score float32, days int, text string) Hit {
		return Hit{ID: id, Score: score, Source: "hook:claude-code:s", Created: now.AddDate(0, 0, -days), Text: text}
	}
	oldAns := hit(1, 0.72, 40, "User: how do we deploy the api?\n\nAssistant: Through the Jenkins job.")
	newAns := hit(2, 0.70, 3, "User: How do we deploy the API\n\nAssistant: Jenkins is gone; GitHub Actions now.")
	hits := []Hit{oldAns, newAns}
	s.PreferNewer(hits)
	if hits[0].ID != 2 {
		t.Fatalf("newer answer to the same question should go first, got #%d", hits[0].ID)
	}

	other := hit(3, 0.70, 3, "User: how do we roll back the api?\n\nAssistant: Redeploy the previous tag.")
	hits = []Hit{oldAns, other}
	s.PreferNewer(hits)
	if hits[0].ID != 1 {
		t.Fatal("a different question must not jump ahead on the hash fallback")
	}

	far := hit(4, 0.60, 3, newAns.Text)
	hits = []Hit{oldAns, far}
	s.PreferNewer(hits)
	if hits[0].ID != 1 {
		t.Fatal("a much weaker match stays below, same question or not")
	}
}
