package webapi

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Bots/memport/internal/memory"
)

func newTestMem(t *testing.T) *memory.PortableMemory {
	t.Helper()
	dir, err := os.MkdirTemp("", "memport-webapi-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	mem, err := memory.Open(dir, memory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mem.Close() })
	return mem
}

func TestStatsHandler(t *testing.T) {
	mux := NewMux(newTestMem(t))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/stats", nil))
	if w.Code != 200 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var stats memory.Stats
	if err := json.Unmarshal(w.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Facts != 0 {
		t.Fatalf("expected empty store, got %d facts", stats.Facts)
	}
}

func TestRememberAndRecallRoundTrip(t *testing.T) {
	mux := NewMux(newTestMem(t))

	body, _ := json.Marshal(map[string]string{"text": "my favorite editor is neovim"})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/remember", bytes.NewReader(body)))
	if w.Code != 200 {
		t.Fatalf("remember status = %d, body = %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/recall?q=what+is+my+favorite+editor", nil))
	if w.Code != 200 {
		t.Fatalf("recall status = %d, body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "neovim") {
		t.Fatalf("expected recall to surface the fact, got: %s", w.Body.String())
	}
}

func TestRememberRejectsEmptyText(t *testing.T) {
	mux := NewMux(newTestMem(t))
	body, _ := json.Marshal(map[string]string{"text": "   "})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/remember", bytes.NewReader(body)))
	if w.Code != 400 {
		t.Fatalf("expected 400 for empty text, got %d", w.Code)
	}
}

func TestFactsSetAndList(t *testing.T) {
	mux := NewMux(newTestMem(t))

	body, _ := json.Marshal(map[string]string{"entity": "self", "key": "timezone", "value": "MST"})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/facts", bytes.NewReader(body)))
	if w.Code != 200 {
		t.Fatalf("facts set status = %d, body = %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/facts", nil))
	if w.Code != 200 {
		t.Fatalf("facts list status = %d, body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "MST") {
		t.Fatalf("expected the fact we just set, got: %s", w.Body.String())
	}

	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/facts?entity=someone-else", nil))
	if w.Code != 200 {
		t.Fatalf("facts list (filtered) status = %d, body = %s", w.Code, w.Body.String())
	}
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("expected empty list for unknown entity, got: %s", w.Body.String())
	}
}

func TestFactsSetRejectsMissingFields(t *testing.T) {
	mux := NewMux(newTestMem(t))
	body, _ := json.Marshal(map[string]string{"entity": "self"})
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/facts", bytes.NewReader(body)))
	if w.Code != 400 {
		t.Fatalf("expected 400 for missing key/value, got %d", w.Code)
	}
}

func TestStaticFallbackServesIndex(t *testing.T) {
	mux := NewMux(newTestMem(t))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/recall", nil))
	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "<main id=\"app\">") {
		t.Fatalf("expected index.html fallback, got: %s", w.Body.String())
	}
}
