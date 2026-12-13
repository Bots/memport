// Package webapi is a thin JSON REST layer over memory.PortableMemory,
// for memport-web. It duplicates no logic: every handler parses a
// request, calls the exact same PortableMemory method the CLI/TUI/MCP
// server call, and marshals the result. No parallel code path to
// drift out of sync with the rest of memport.
package webapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/structured"
	"github.com/Bots/memport/internal/vectorstore"
)

// Tenant is the one memory a request may touch. App handlers get it
// as a parameter from the route wrapper and have no other way to
// reach a memory: there is no package-level or server-wide memory to
// fall back on, so a handler can't serve one tenant's data to another
// by mistake.
type Tenant struct {
	Mem *memory.PortableMemory
	// Hosted hides server-side details (filesystem paths) from
	// responses.
	Hosted bool
}

type tenantFunc func(w http.ResponseWriter, r *http.Request, t *Tenant)

// tenantRoutes is every endpoint that reads or writes a memory. Each
// is registered through a resolver that decides whose memory it is.
var tenantRoutes = []struct {
	pattern string
	fn      tenantFunc
}{
	{"GET /api/stats", apiStats},
	{"POST /api/remember", apiRemember},
	{"GET /api/recall", apiRecall},
	{"POST /api/recall", apiRecall},
	{"GET /api/facts", apiFactsList},
	{"POST /api/facts", apiFactsSet},
	{"DELETE /api/facts/{entity}/{key}", apiFactsDelete},
	{"GET /api/wiki/pages", apiWikiPages},
	{"GET /api/wiki/pages/{category}/{slug}", apiWikiPageDetail},
	{"GET /api/wiki/review", apiWikiReview},
	{"POST /api/wiki/confirm", apiWikiConfirm},
	{"GET /api/memories", apiMemoriesRecent},
	{"DELETE /api/memories/{id}", apiMemoryForget},
	{"DELETE /api/memories", apiMemoriesForgetSource},
	{"POST /api/capture", apiCaptureSet},
	{"POST /api/reembed", apiReembed},
	{"GET /api/export", apiExport},
	{"POST /api/hook/capture", apiHookCapture},
	{"POST /api/hook/recall", apiHookRecall},
}

// resolver finds the memory for a request. done is called when the
// request finishes. A nil tenant with a nil error means "not logged
// in"; status says what to answer.
type resolver func(r *http.Request) (t *Tenant, done func(), status int, err error)

func registerTenantRoutes(mux *http.ServeMux, resolve resolver, guard func(r *http.Request, t *Tenant) (int, error)) {
	for _, rt := range tenantRoutes {
		fn := rt.fn
		mux.HandleFunc(rt.pattern, func(w http.ResponseWriter, r *http.Request) {
			t, done, status, err := resolve(r)
			if t == nil {
				if err == nil {
					err = errors.New("login required")
				}
				writeErr(w, status, err)
				return
			}
			defer done()
			if guard != nil {
				if status, err := guard(r, t); err != nil {
					writeErr(w, status, err)
					return
				}
			}
			fn(w, r, t)
		})
	}
}

// NewMux is NewHandler without auth: the local-only default.
func NewMux(mem *memory.PortableMemory) http.Handler {
	h, err := NewHandler(mem, nil)
	if err != nil {
		panic(err) // only auth config can fail, and there is none here
	}
	return h
}

// NewHandler serves one memory: locally with no login (auth nil), or
// behind the single-password login. The JSON API is under /api/, the
// embedded frontend everywhere else: the landing page at "/", the app
// at "/app". With auth, everything but the landing page, login and
// /healthz needs a session. For many accounts see NewHosted.
func NewHandler(mem *memory.PortableMemory, auth *Auth) (http.Handler, error) {
	if auth != nil {
		if err := auth.init(); err != nil {
			return nil, err
		}
	}
	mux := http.NewServeMux()
	single := &Tenant{Mem: mem}
	registerTenantRoutes(mux, func(*http.Request) (*Tenant, func(), int, error) {
		return single, func() {}, 0, nil
	}, nil)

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

func apiStats(w http.ResponseWriter, r *http.Request, t *Tenant) {
	stats, err := t.Mem.Stats()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if t.Hosted {
		stats.Root = ""
	}
	writeJSON(w, http.StatusOK, stats)
}

type rememberRequest struct {
	Text   string `json:"text"`
	Entity string `json:"entity,omitempty"`
	Source string `json:"source,omitempty"`
}

func apiRemember(w http.ResponseWriter, r *http.Request, t *Tenant) {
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
	result, err := t.Mem.Remember(req.Text, req.Entity, source)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// apiRecall takes ?q= (GET, handy for curl) or {"q": ..., "k": ...}
// (POST, what the web app uses: the query then stays out of URLs,
// proxy logs and browser history).
func apiRecall(w http.ResponseWriter, r *http.Request, t *Tenant) {
	q, rawK := r.URL.Query().Get("q"), r.URL.Query().Get("k")
	if r.Method == http.MethodPost {
		var req struct {
			Q string `json:"q"`
			K int    `json:"k"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, errors.New(`want {"q": ...}`))
			return
		}
		q, rawK = req.Q, strconv.Itoa(req.K)
	}
	q = strings.TrimSpace(q)
	if q == "" {
		writeErr(w, http.StatusBadRequest, errors.New("q is required"))
		return
	}
	topK := 5
	if rawK != "" {
		if n, err := strconv.Atoi(rawK); err == nil && n > 0 && n <= 50 {
			topK = n
		}
	}
	result, err := t.Mem.Recall(q, topK)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func apiFactsList(w http.ResponseWriter, r *http.Request, t *Tenant) {
	entity := r.URL.Query().Get("entity")
	facts, err := t.Mem.Structured.AllFacts()
	if entity != "" {
		facts, err = t.Mem.Structured.EntityFacts(entity)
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

func apiFactsSet(w http.ResponseWriter, r *http.Request, t *Tenant) {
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
	if err := t.Mem.SetFact(req.Entity, req.Key, req.Value, source); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	fact, err := t.Mem.GetFact(req.Entity, req.Key)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, fact)
}

func apiFactsDelete(w http.ResponseWriter, r *http.Request, t *Tenant) {
	ok, err := t.Mem.DeleteFact(r.PathValue("entity"), r.PathValue("key"))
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
func apiMemoriesRecent(w http.ResponseWriter, r *http.Request, t *Tenant) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 500 {
			limit = n
		}
	}
	hits, err := t.Mem.Recent(limit, r.URL.Query().Get("source"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if hits == nil {
		hits = []vectorstore.Hit{}
	}
	writeJSON(w, http.StatusOK, hits)
}

func apiMemoryForget(w http.ResponseWriter, r *http.Request, t *Tenant) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad memory id"))
		return
	}
	ok, err := t.Mem.Forget(id)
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
func apiMemoriesForgetSource(w http.ResponseWriter, r *http.Request, t *Tenant) {
	source := r.URL.Query().Get("source")
	if source == "" {
		writeErr(w, http.StatusBadRequest, errors.New("source is required"))
		return
	}
	n, err := t.Mem.ForgetSource(source)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"deleted": n})
}

// CaptureSet pauses or resumes automatic capture: {"paused": true}.
func apiCaptureSet(w http.ResponseWriter, r *http.Request, t *Tenant) {
	var req struct {
		Paused *bool `json:"paused"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Paused == nil {
		writeErr(w, http.StatusBadRequest, errors.New(`want {"paused": true|false}`))
		return
	}
	if err := t.Mem.SetCapturePaused(*req.Paused); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"capture_paused": t.Mem.CapturePaused()})
}

// Export serves the same bundle `memport export` writes, as a file
// download. ?download=0 returns it inline instead (handy for curl).
func apiExport(w http.ResponseWriter, r *http.Request, t *Tenant) {
	b, err := t.Mem.Export()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if t.Hosted {
		b.Root = ""
	}
	if r.URL.Query().Get("download") != "0" {
		w.Header().Set("Content-Disposition", `attachment; filename="memport-export.json"`)
	}
	writeJSON(w, http.StatusOK, b)
}

// ---- hooks over HTTP ------------------------------------------------
// The same capture and recall the local `memport hook` commands do,
// for hooks on other machines (memport hook --remote).

func apiHookCapture(w http.ResponseWriter, r *http.Request, t *Tenant) {
	var req struct {
		Text      string `json:"text"`
		User      string `json:"user"`
		Assistant string `json:"assistant"`
		Entity    string `json:"entity"`
		Source    string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New(`want {"user": ..., "assistant": ...} or {"text": ...}`))
		return
	}
	text := req.Text
	if text == "" {
		text = hooks.Turn(req.User, req.Assistant)
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = "remote-hook"
	}
	res, err := hooks.Capture(t.Mem, text, req.Entity, source)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stored": res.Stored, "skipped": res.Skipped, "redacted": res.Redacted})
}

func apiHookRecall(w http.ResponseWriter, r *http.Request, t *Tenant) {
	var req struct {
		Prompt   string  `json:"prompt"`
		K        int     `json:"k"`
		MinScore float32 `json:"min_score"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New(`want {"prompt": ...}`))
		return
	}
	if req.K <= 0 || req.K > 20 {
		req.K = 5
	}
	if req.MinScore <= 0 {
		req.MinScore = hooks.DefaultMinScore
	}
	ctx, err := hooks.RecallContext(t.Mem, req.Prompt, req.K, req.MinScore)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"context": ctx})
}

func apiReembed(w http.ResponseWriter, r *http.Request, t *Tenant) {
	n, err := t.Mem.Reembed()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("re-embedded %d before failing: %w", n, err))
		return
	}
	stale, _ := t.Mem.Vector.StaleModelCount()
	writeJSON(w, http.StatusOK, map[string]int{"reembedded": n, "stale_model_chunks": stale})
}
