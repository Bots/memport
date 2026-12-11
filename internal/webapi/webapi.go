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
)

type Handler struct {
	Mem *memory.PortableMemory
}

// NewMux wires the JSON API under /api/ and serves the embedded
// static frontend for everything else.
func NewMux(mem *memory.PortableMemory) *http.ServeMux {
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

	mux.Handle("/", StaticHandler())
	return mux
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
