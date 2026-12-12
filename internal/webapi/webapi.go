// Package webapi is a thin JSON REST layer over memory.PortableMemory,
// for memport-web. It duplicates no logic: every handler parses a
// request, calls the exact same PortableMemory method the CLI/TUI/MCP
// server call, and marshals the result. No parallel code path to
// drift out of sync with the rest of memport.
package webapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/structured"
	"github.com/Bots/memport/internal/vectorstore"
)

type Handler struct {
	Mem *memory.PortableMemory
}

// NewMux is NewHandler without auth: the local-only default.
func NewMux(mem *memory.PortableMemory) http.Handler {
	h, err := NewHandler(mem, nil)
	if err != nil {
		panic(err) // only auth config can fail, and there is none here
	}
	return h
}

// NewHandler wires the JSON API under /api/ and serves the embedded
// static frontend for everything else: the project landing page at
// "/", the app itself at "/app". With auth non-nil, everything but
// the landing page, login and /healthz needs a session.
func NewHandler(mem *memory.PortableMemory, auth *Auth) (http.Handler, error) {
	if auth != nil {
		if err := auth.init(); err != nil {
			return nil, err
		}
	}
	h := &Handler{Mem: mem}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/stats", h.Stats)
	mux.HandleFunc("POST /api/remember", h.Remember)
	mux.HandleFunc("GET /api/recall", h.Recall)
	mux.HandleFunc("GET /api/facts", h.FactsList)
	mux.HandleFunc("POST /api/facts", h.FactsSet)
	mux.HandleFunc("GET /api/wiki/pages", h.WikiPages)
	mux.HandleFunc("GET /api/wiki/pages/{category}/{slug}", h.WikiPageDetail)
	mux.HandleFunc("GET /api/wiki/review", h.WikiReview)
	mux.HandleFunc("POST /api/wiki/confirm", h.WikiConfirm)
	mux.HandleFunc("DELETE /api/facts/{entity}/{key}", h.FactsDelete)
	mux.HandleFunc("GET /api/memories", h.MemoriesRecent)
	mux.HandleFunc("DELETE /api/memories/{id}", h.MemoryForget)
	mux.HandleFunc("DELETE /api/memories", h.MemoriesForgetSource)
	mux.HandleFunc("POST /api/capture", h.CaptureSet)
	mux.HandleFunc("GET /api/export", h.Export)
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"auth": auth != nil})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})

	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		if auth == nil || auth.validSession(r) {
			http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
			return
		}
		serveStaticFile(w, r, "login.html")
	})
	if auth != nil {
		mux.HandleFunc("POST /login", auth.handleLogin)
		mux.HandleFunc("POST /logout", auth.handleLogout)
	}

	mux.Handle("/", StaticHandler())

	var handler http.Handler = mux
	if auth != nil {
		handler = auth.wrap(handler)
	} else {
		handler = sameOriginWrites(handler)
	}
	return securityHeaders(handler), nil
}

// sameOriginWrites refuses cross-site POSTs even with no auth: a
// local tool on 127.0.0.1 is still reachable from any web page the
// user has open, so a random site must not be able to write facts.
func sameOriginWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("Referrer-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			hd.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func (h *Handler) Stats(w http.ResponseWriter, r *http.Request) {
	stats, err := h.Mem.Stats()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

type rememberRequest struct {
	Text   string `json:"text"`
	Entity string `json:"entity,omitempty"`
	Source string `json:"source,omitempty"`
}

func (h *Handler) Remember(w http.ResponseWriter, r *http.Request) {
	var req rememberRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeErr(w, http.StatusBadRequest, errors.New("text is required"))
		return
	}
	source := req.Source
	if source == "" {
		source = "web"
	}
	result, err := h.Mem.Remember(req.Text, req.Entity, source)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) Recall(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, http.StatusBadRequest, errors.New("q is required"))
		return
	}
	topK := 5
	if raw := r.URL.Query().Get("k"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			topK = n
		}
	}
	result, err := h.Mem.Recall(q, topK)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) FactsList(w http.ResponseWriter, r *http.Request) {
	entity := r.URL.Query().Get("entity")
	facts, err := h.Mem.Structured.AllFacts()
	if entity != "" {
		facts, err = h.Mem.Structured.EntityFacts(entity)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if facts == nil {
		facts = []structured.Fact{}
	}
	writeJSON(w, http.StatusOK, facts)
}

type factSetRequest struct {
	Entity string `json:"entity"`
	Key    string `json:"key"`
	Value  string `json:"value"`
	Source string `json:"source,omitempty"`
}

func (h *Handler) FactsSet(w http.ResponseWriter, r *http.Request) {
	var req factSetRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Entity == "" || req.Key == "" || req.Value == "" {
		writeErr(w, http.StatusBadRequest, errors.New("entity, key and value are all required"))
		return
	}
	source := req.Source
	if source == "" {
		source = "web"
	}
	if err := h.Mem.SetFact(req.Entity, req.Key, req.Value, source); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	fact, err := h.Mem.GetFact(req.Entity, req.Key)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, fact)
}

func (h *Handler) FactsDelete(w http.ResponseWriter, r *http.Request) {
	ok, err := h.Mem.DeleteFact(r.PathValue("entity"), r.PathValue("key"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such fact"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// MemoriesRecent lists the newest stored memories, so what agents
// captured can be checked: ?limit=N&source=<prefix>.
func (h *Handler) MemoriesRecent(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	hits, err := h.Mem.Recent(limit, r.URL.Query().Get("source"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if hits == nil {
		hits = []vectorstore.Hit{}
	}
	writeJSON(w, http.StatusOK, hits)
}

func (h *Handler) MemoryForget(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad memory id"))
		return
	}
	ok, err := h.Mem.Forget(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such memory"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// MemoriesForgetSource deletes everything stored under one exact
// source (?source=...), e.g. a whole agent session.
func (h *Handler) MemoriesForgetSource(w http.ResponseWriter, r *http.Request) {
	source := r.URL.Query().Get("source")
	if source == "" {
		writeErr(w, http.StatusBadRequest, errors.New("source is required"))
		return
	}
	n, err := h.Mem.ForgetSource(source)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"deleted": n})
}

// CaptureSet pauses or resumes automatic capture: {"paused": true}.
func (h *Handler) CaptureSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paused *bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Paused == nil {
		writeErr(w, http.StatusBadRequest, errors.New(`want {"paused": true|false}`))
		return
	}
	if err := h.Mem.SetCapturePaused(*req.Paused); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"capture_paused": h.Mem.CapturePaused()})
}

// Export serves the same bundle `memport export` writes, as a file
// download. ?download=0 returns it inline instead (handy for curl).
func (h *Handler) Export(w http.ResponseWriter, r *http.Request) {
	b, err := h.Mem.Export()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if r.URL.Query().Get("download") != "0" {
		w.Header().Set("Content-Disposition", `attachment; filename="memport-export.json"`)
	}
	writeJSON(w, http.StatusOK, b)
}
