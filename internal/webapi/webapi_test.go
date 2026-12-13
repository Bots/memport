package webapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if !strings.Contains(w.Body.String(), `<main id="app"`) {
		t.Fatalf("expected app shell fallback, got: %s", w.Body.String())
	}
}

func TestRootServesLanding(t *testing.T) {
	mux := NewMux(newTestMem(t))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "bring your own memory") || strings.Contains(body, `<main id="app"`) {
		t.Fatalf("expected the landing page at /, got: %.200s", body)
	}
}

func TestAppPathServesAppShell(t *testing.T) {
	mux := NewMux(newTestMem(t))
	for _, path := range []string{"/app", "/app/"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: status = %d", path, w.Code)
		}
		if !strings.Contains(w.Body.String(), `<main id="app"`) {
			t.Fatalf("%s: expected app shell, got: %.200s", path, w.Body.String())
		}
	}
}

func TestStaticAssetsServed(t *testing.T) {
	mux := NewMux(newTestMem(t))
	for _, path := range []string{"/styles.css", "/landing.css", "/app.js", "/landing.js", "/favicon.svg"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || strings.Contains(w.Body.String(), "<!DOCTYPE html>") {
			t.Fatalf("%s: status = %d, expected the asset itself not an HTML fallback", path, w.Code)
		}
	}
}

func TestExportHandler(t *testing.T) {
	mux := NewMux(newTestMem(t))
	body, _ := json.Marshal(map[string]string{"entity": "self", "key": "timezone", "value": "MST"})
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/facts", bytes.NewReader(body)))

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/export", nil))
	if w.Code != 200 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if cd := w.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Fatalf("expected a download, Content-Disposition = %q", cd)
	}
	var b memory.ExportBundle
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Facts) != 1 || b.Facts[0].Value != "MST" {
		t.Fatalf("expected the one fact we set, got %+v", b.Facts)
	}

	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/export?download=0", nil))
	if cd := w.Header().Get("Content-Disposition"); cd != "" {
		t.Fatalf("download=0 should be inline, got Content-Disposition = %q", cd)
	}
}

func TestForgetAndPauseHandlers(t *testing.T) {
	mem := newTestMem(t)
	mux := NewMux(mem)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	if _, err := mem.Remember("the CI test on the api repo keeps flaking", "", "hook:a:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.Remember("caddy fronts every service on the box", "", "hook:a:2"); err != nil {
		t.Fatal(err)
	}
	if err := mem.SetFact("self", "editor", "neovim", "manual"); err != nil {
		t.Fatal(err)
	}

	w := do("GET", "/api/memories?source=hook:", "")
	var hits []struct{ ID int64 }
	if err := json.Unmarshal(w.Body.Bytes(), &hits); err != nil || len(hits) != 2 {
		t.Fatalf("recent: %d %s", w.Code, w.Body)
	}
	if w := do("DELETE", fmt.Sprintf("/api/memories/%d", hits[0].ID), ""); w.Code != 200 {
		t.Fatalf("forget: %d %s", w.Code, w.Body)
	}
	if w := do("DELETE", fmt.Sprintf("/api/memories/%d", hits[0].ID), ""); w.Code != 404 {
		t.Fatalf("forget twice: %d", w.Code)
	}
	if w := do("DELETE", "/api/memories?source=hook:a:1", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"deleted":1`) {
		t.Fatalf("forget source: %d %s", w.Code, w.Body)
	}
	if w := do("DELETE", "/api/facts/self/editor", ""); w.Code != 200 {
		t.Fatalf("delete fact: %d %s", w.Code, w.Body)
	}
	if f, _ := mem.GetFact("self", "editor"); f != nil {
		t.Fatal("fact still there")
	}
	if w := do("POST", "/api/capture", `{"paused":true}`); w.Code != 200 || !mem.CapturePaused() {
		t.Fatalf("pause: %d %s", w.Code, w.Body)
	}
	if w := do("POST", "/api/capture", `{}`); w.Code != 400 {
		t.Fatalf("pause without a value: %d", w.Code)
	}
	if w := do("GET", "/api/stats", ""); !strings.Contains(w.Body.String(), `"capture_paused":true`) {
		t.Fatalf("stats: %s", w.Body)
	}
}

func TestWikiEndpointsRefuseTraversal(t *testing.T) {
	mem := newTestMem(t)
	outside := mem.Root + "-outside.md"
	if err := os.WriteFile(outside, []byte("---\ntitle: secret\n---\nOTHER TENANT DATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(outside) })
	mux := NewMux(mem)
	rel := "..%2F..%2F..%2F" + strings.TrimSuffix(filepath.Base(outside), ".md")
	for _, p := range []string{
		"/api/wiki/pages/entities/" + rel,
		"/api/wiki/pages/entities/..%2F..%2F..%2F..%2F..%2Fetc%2Fpasswd",
		"/api/wiki/pages/..%2F..%2F" + "x/" + rel,
		"/api/wiki/pages/entities/%2E%2E",
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 404 || strings.Contains(w.Body.String(), "OTHER TENANT") {
			t.Errorf("GET %s -> %d %s", p, w.Code, w.Body)
		}
	}
	body := fmt.Sprintf(`{"category":"entities","slug":"../../../%s"}`, strings.TrimSuffix(filepath.Base(outside), ".md"))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/wiki/confirm", strings.NewReader(body)))
	if w.Code != 404 {
		t.Errorf("confirm traversal -> %d %s", w.Code, w.Body)
	}
	pages, _ := mem.Wiki.ListPages()
	if len(pages) != 0 {
		t.Errorf("confirm traversal copied the outside file into the wiki: %v", pages)
	}
}
