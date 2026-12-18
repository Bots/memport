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
	"time"

	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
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
	// Actor says who is asking, for the forget log: "web" for a browser
	// session, `token "<name>"` for an API token.
	Actor string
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
	{"POST /api/import", apiImport},
	{"GET /api/trash", apiTrash},
	{"POST /api/trash/{id}/restore", apiRestore},
	{"GET /api/forget-log", apiForgetLog},
	{"POST /api/prune", apiPrune},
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
	result, err := t.Mem.Remember(req.Text, source)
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
	ok, err := t.Mem.ForgetBy(id, t.actor())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("no such memory"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "restorable_days": vectorstore.TrashDays})
}

func (t *Tenant) actor() string {
	if t.Actor == "" {
		return "web"
	}
	return t.Actor
}

// trashItem is one forgotten memory, as the API shows it.
type trashItem struct {
	ID        int64   `json:"id"`
	Text      string  `json:"text"`
	Source    string  `json:"source"`
	Created   float64 `json:"created"`
	DeletedAt float64 `json:"deleted_at"`
	DeletedBy string  `json:"deleted_by"`
	PurgeAt   float64 `json:"purge_at"`
}

func apiTrash(w http.ResponseWriter, r *http.Request, t *Tenant) {
	items, err := t.Mem.Trash()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	out := []trashItem{}
	for _, it := range items {
		out = append(out, trashItem{ID: it.ID, Text: it.Text, Source: it.Source,
			Created: unix(it.Created), DeletedAt: unix(it.DeletedAt), DeletedBy: it.DeletedBy,
			PurgeAt: unix(it.DeletedAt.Add(vectorstore.TrashDays * 24 * time.Hour))})
	}
	writeJSON(w, http.StatusOK, map[string]any{"trash": out, "days": vectorstore.TrashDays})
}

func apiRestore(w http.ResponseWriter, r *http.Request, t *Tenant) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad memory id"))
		return
	}
	ok, err := t.Mem.Restore(id, t.actor())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("not in the trash (restorable for 7 days after forgetting)"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"restored": true})
}

func apiForgetLog(w http.ResponseWriter, r *http.Request, t *Tenant) {
	entries, err := t.Mem.ForgetLog(200)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	type line struct {
		At      float64 `json:"at"`
		Action  string  `json:"action"`
		ID      int64   `json:"id"`
		Source  string  `json:"source"`
		Preview string  `json:"preview"`
		By      string  `json:"by"`
	}
	out := []line{}
	for _, e := range entries {
		out = append(out, line{unix(e.At), e.Action, e.ChunkID, e.Source, e.Preview, e.By})
	}
	writeJSON(w, http.StatusOK, map[string]any{"log": out})
}

// apiPrune applies today's capture filters to stored captures:
// {"dry_run": true} lists what would go, otherwise it goes to the trash.
func apiPrune(w http.ResponseWriter, r *http.Request, t *Tenant) {
	var req struct {
		DryRun bool `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New(`want {"dry_run": true|false}`))
		return
	}
	pruned, err := hooks.Prune(t.Mem, req.DryRun)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pruned": pruned, "dry_run": req.DryRun})
}

func unix(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// MemoriesForgetSource deletes everything stored under one exact
// source (?source=...), e.g. a whole agent session.
func apiMemoriesForgetSource(w http.ResponseWriter, r *http.Request, t *Tenant) {
	source := r.URL.Query().Get("source")
	if source == "" {
		writeErr(w, http.StatusBadRequest, errors.New("source is required"))
		return
	}
	n, err := t.Mem.ForgetSourceBy(source, t.actor())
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

// apiImport takes memories from another store ({"memories": [...]}, the
// shape /api/export and `memport export` write), keeping their source
// and date and skipping text already stored. `memport push` sends the
// laptop's memory this way, a batch at a time.
func apiImport(w http.ResponseWriter, r *http.Request, t *Tenant) {
	var req struct {
		Memories []memory.ExportMemory `json:"memories"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New(`want {"memories": [{"text", "source", "created"}, ...]}`))
		return
	}
	res, err := t.Mem.Import(req.Memories)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func apiHookCapture(w http.ResponseWriter, r *http.Request, t *Tenant) {
	var req struct {
		Text      string `json:"text"`
		User      string `json:"user"`
		Assistant string `json:"assistant"`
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
	res, err := hooks.Capture(t.Mem, text, source)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stored": res.Stored, "skipped": res.Skipped, "redacted": res.Redacted})
}

func apiHookRecall(w http.ResponseWriter, r *http.Request, t *Tenant) {
	var req struct {
		Prompt     string  `json:"prompt"`
		K          int     `json:"k"`
		MinScore   float32 `json:"min_score"`
		SkipSource string  `json:"skip_source"` // the asking agent's own session
		// the asking machine's UTC offset, so dates read as its user's
		UTCOffsetMinutes *int `json:"utc_offset_minutes"`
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
	loc := time.Local
	if o := req.UTCOffsetMinutes; o != nil && *o >= -14*60 && *o <= 14*60 {
		loc = time.FixedZone("", *o*60)
	}
	ctx, err := hooks.RecallContextIn(t.Mem, req.Prompt, req.K, req.MinScore, req.SkipSource, loc)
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
