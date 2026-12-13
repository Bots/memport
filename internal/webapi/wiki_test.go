package webapi

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// longNote mirrors internal/memory's test helper: a note long enough
// to cross the wiki-worthiness threshold and get auto-filed.
func longNote(topic string) string {
	s := ""
	for i := 0; i < 20; i++ {
		s += "this is a long narrative note about " + topic + ". "
	}
	return s
}

func TestWikiPagesAndDetail(t *testing.T) {
	mem := newTestMem(t)
	if _, err := mem.Wiki.WritePageMeta("deploy pipeline", longNote("the deploy pipeline"), "queries", []string{"auto-filed"}, "test", map[string]string{"confidence": "low"}); err != nil {
		t.Fatal(err)
	}
	mux := NewMux(mem)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/wiki/pages", nil))
	if w.Code != 200 {
		t.Fatalf("list status = %d, body = %s", w.Code, w.Body.String())
	}
	var pages []wikiPageSummary
	if err := json.Unmarshal(w.Body.Bytes(), &pages); err != nil {
		t.Fatal(err)
	}
	if len(pages) != 1 {
		t.Fatalf("expected 1 auto-filed page, got %d: %+v", len(pages), pages)
	}
	p := pages[0]
	if p.Confidence != "low" {
		t.Fatalf("expected confidence low, got %q", p.Confidence)
	}

	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/wiki/pages/"+p.Category+"/"+p.Slug, nil))
	if w.Code != 200 {
		t.Fatalf("detail status = %d, body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "deploy pipeline") {
		t.Fatalf("expected the note's body, got: %s", w.Body.String())
	}

	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/wiki/pages/concepts/does-not-exist", nil))
	if w.Code != 404 {
		t.Fatalf("expected 404 for missing page, got %d", w.Code)
	}
}

func TestWikiReviewAndConfirm(t *testing.T) {
	mem := newTestMem(t)
	if _, err := mem.Wiki.WritePageMeta("flaky CI test", longNote("the flaky CI test"), "queries", []string{"auto-filed"}, "test", map[string]string{"confidence": "low"}); err != nil {
		t.Fatal(err)
	}
	mux := NewMux(mem)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/wiki/review", nil))
	if w.Code != 200 {
		t.Fatalf("review status = %d, body = %s", w.Code, w.Body.String())
	}
	var pending []struct{ Category, Slug string }
	if err := json.Unmarshal(w.Body.Bytes(), &pending); err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending page, got %d", len(pending))
	}

	body, _ := json.Marshal(map[string]string{"category": pending[0].Category, "slug": pending[0].Slug})
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/wiki/confirm", bytes.NewReader(body)))
	if w.Code != 200 {
		t.Fatalf("confirm status = %d, body = %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/wiki/review", nil))
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("expected empty review queue after confirm, got: %s", w.Body.String())
	}
}

func TestWikiConfirmRejectsMissingFields(t *testing.T) {
	mux := NewMux(newTestMem(t))
	body, _ := json.Marshal(map[string]string{"category": "queries"})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/wiki/confirm", bytes.NewReader(body)))
	if w.Code != 400 {
		t.Fatalf("expected 400 for missing slug, got %d", w.Code)
	}
}
