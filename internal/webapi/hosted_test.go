package webapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Bots/memport/internal/accounts"
	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/tenants"
)

type hostedEnv struct {
	t     *testing.T
	h     http.Handler
	cfg   *Hosted
	dir   string
	a, b  *accounts.User
	ca    string // session cookies
	cb    string
	admin string
}

const testPW = "correct horse battery"

func newHostedEnv(t *testing.T, quota int64) *hostedEnv {
	t.Helper()
	dir := t.TempDir()
	acc, err := accounts.Open(filepath.Join(dir, "accounts.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { acc.Close() })
	pool, err := tenants.NewPool(filepath.Join(dir, "tenants"), 4, func(root string) (*memory.PortableMemory, error) {
		return memory.Open(root, memory.Options{Embedder: embeddings.NewHashEmbedder()})
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	cfg := &Hosted{Accounts: acc, Pool: pool, QuotaBytes: quota, BaseURL: "https://memport.example.com"}
	h, err := NewHosted(cfg)
	if err != nil {
		t.Fatal(err)
	}
	e := &hostedEnv{t: t, h: h, cfg: cfg, dir: dir}
	mk := func(email string, admin bool) (*accounts.User, string) {
		u, err := acc.CreateUser(email, admin, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := acc.SetPassword(u.ID, testPW); err != nil {
			t.Fatal(err)
		}
		tok, _, err := acc.NewSession(u.ID, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return u, tok
	}
	e.a, e.ca = mk("alice@example.com", true)
	e.b, e.cb = mk("bob@example.com", false)
	e.admin = e.ca
	return e
}

func (e *hostedEnv) do(cookie, method, path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	return w
}

// fill gives tenant A one of everything, all marked "ALPHA".
func (e *hostedEnv) fillA() (chunkID int64, wikiSlug string) {
	e.t.Helper()
	long := "ALPHA private note: " + strings.Repeat("the staging cluster runs on three nodes in helsinki and we rotate the deploy keys monthly. ", 6)
	if w := e.do(e.ca, "POST", "/api/remember", `{"text":"my favorite city is ALPHAville","source":"alpha:s1"}`); w.Code != 200 {
		e.t.Fatalf("A remember: %d %s", w.Code, w.Body)
	}
	if w := e.do(e.ca, "POST", "/api/remember", fmt.Sprintf(`{"text":%q,"source":"alpha:s1"}`, long)); w.Code != 200 {
		e.t.Fatalf("A remember long: %d %s", w.Code, w.Body)
	}
	// memport doesn't file wiki pages itself any more: put one in A's
	// wiki the way an older version (or the user) would have
	mem, release, err := e.cfg.Pool.Acquire(e.a.TenantID)
	if err != nil {
		e.t.Fatal(err)
	}
	_, err = mem.Wiki.WritePageMeta("ALPHA staging notes", long, "queries", []string{"auto-filed"}, "alpha:s1", map[string]string{"confidence": "low"})
	release()
	if err != nil {
		e.t.Fatal(err)
	}
	var mems []struct{ ID int64 }
	_ = json.Unmarshal(e.do(e.ca, "GET", "/api/memories", "").Body.Bytes(), &mems)
	if len(mems) == 0 {
		e.t.Fatal("A has no memories")
	}
	var pages []struct{ Category, Slug string }
	_ = json.Unmarshal(e.do(e.ca, "GET", "/api/wiki/pages", "").Body.Bytes(), &pages)
	if len(pages) == 0 {
		e.t.Fatal("A has no wiki page ")
	}
	return mems[0].ID, pages[0].Category + "/" + pages[0].Slug
}

var pathParam = regexp.MustCompile(`\{[a-z]+\}`)

// queryEcho is recall echoing B's own query back; not A's data.
var queryEcho = regexp.MustCompile(`"Query":"[^"]*"`)

func TestHostedEveryTenantRouteNeedsASession(t *testing.T) {
	e := newHostedEnv(t, 0)
	for _, rt := range tenantRoutes {
		method, path, _ := strings.Cut(rt.pattern, " ")
		path = pathParam.ReplaceAllString(path, "x")
		if strings.Contains(path, "{id}") || strings.HasSuffix(rt.pattern, "{id}") {
			path = strings.Replace(path, "x", "1", 1)
		}
		for _, cookie := range []string{"", "forged-session-value", e.ca + "x"} {
			w := e.do(cookie, method, path, "{}")
			if w.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with cookie %q -> %d, want 401", method, path, cookie, w.Code)
			}
		}
	}
	for _, p := range []string{"/app", "/app.js", "/api/account", "/api/admin/users", "/api/export"} {
		if w := e.do("", "GET", p, ""); w.Code != http.StatusUnauthorized && w.Code != http.StatusSeeOther {
			t.Errorf("anonymous GET %s -> %d", p, w.Code)
		}
	}
	for _, p := range []string{"/", "/login", "/welcome", "/healthz", "/landing.css"} {
		if w := e.do("", "GET", p, ""); w.Code != 200 {
			t.Errorf("public GET %s -> %d", p, w.Code)
		}
	}
}

func TestHostedTenantsAreIsolated(t *testing.T) {
	e := newHostedEnv(t, 0)
	chunkID, slug := e.fillA()

	// everything B can read must be free of A's data
	reads := []string{
		"/api/stats", "/api/recall?q=ALPHAville", "/api/recall?q=what+is+my+favorite+city",
		"/api/recall?q=staging+cluster+helsinki",
		"/api/memories", "/api/memories?source=alpha:", "/api/wiki/pages", "/api/wiki/review",
		"/api/wiki/pages/" + slug, "/api/export?download=0",
	}
	for _, p := range reads {
		w := e.do(e.cb, "GET", p, "")
		body := queryEcho.ReplaceAllString(w.Body.String(), "")
		if strings.Contains(strings.ToLower(body), "alpha") || strings.Contains(body, "helsinki") {
			t.Errorf("B GET %s leaked A's data: %d %s", p, w.Code, w.Body)
		}
	}
	if w := e.do(e.cb, "GET", "/api/wiki/pages/"+slug, ""); w.Code != 404 {
		t.Errorf("B reading A's wiki page -> %d", w.Code)
	}

	// B's writes and deletes aimed at A's ids must not touch A
	if w := e.do(e.cb, "DELETE", fmt.Sprintf("/api/memories/%d", chunkID), ""); w.Code != 404 {
		t.Errorf("B deleting A's memory #%d -> %d", chunkID, w.Code)
	}
	if w := e.do(e.cb, "DELETE", "/api/memories?source=alpha:s1", ""); !strings.Contains(w.Body.String(), `"deleted":0`) {
		t.Errorf("B forgetting A's source -> %s", w.Body)
	}
	cat, s, _ := strings.Cut(slug, "/")
	if w := e.do(e.cb, "POST", "/api/wiki/confirm", fmt.Sprintf(`{"category":%q,"slug":%q}`, cat, s)); w.Code != 404 {
		t.Errorf("B confirming A's wiki page -> %d", w.Code)
	}
	if w := e.do(e.cb, "POST", "/api/capture", `{"paused":true}`); w.Code != 200 {
		t.Fatalf("B pause: %d", w.Code)
	}

	// A still has everything, unpaused
	if w := e.do(e.ca, "GET", fmt.Sprintf("/api/memories?limit=100"), ""); !strings.Contains(w.Body.String(), fmt.Sprintf(`"ID":%d`, chunkID)) {
		t.Errorf("A lost memory #%d", chunkID)
	}
	if w := e.do(e.ca, "GET", "/api/stats", ""); !strings.Contains(w.Body.String(), `"capture_paused":false`) {
		t.Errorf("B's pause leaked into A: %s", w.Body)
	}
	if w := e.do(e.ca, "GET", "/api/wiki/pages/"+slug, ""); w.Code != 200 {
		t.Errorf("A can't read its own page: %d", w.Code)
	}

	// no server paths in responses
	for _, p := range []string{"/api/stats", "/api/export?download=0"} {
		if w := e.do(e.ca, "GET", p, ""); strings.Contains(w.Body.String(), e.dir) || strings.Contains(w.Body.String(), `"root"`) {
			t.Errorf("%s exposes the server path: %s", p, w.Body)
		}
	}

	// on disk: two separate roots
	for _, u := range []*accounts.User{e.a, e.b} {
		if _, err := os.Stat(filepath.Join(e.dir, "tenants", u.TenantID, "vectors.db")); err != nil {
			t.Errorf("tenant dir for %s: %v", u.Email, err)
		}
	}
}

func TestHostedAdminSeesAccountsNotMemories(t *testing.T) {
	e := newHostedEnv(t, 0)
	e.fillA()
	for _, p := range []string{"/api/admin/users", "/api/admin/waitlist"} {
		if w := e.do(e.cb, "GET", p, ""); w.Code != 404 {
			t.Errorf("non-admin %s -> %d", p, w.Code)
		}
	}
	w := e.do(e.admin, "GET", "/api/admin/users", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "bob@example.com") {
		t.Fatalf("admin users: %d %s", w.Code, w.Body)
	}
	if strings.Contains(strings.ToLower(w.Body.String()), "alpha") || strings.Contains(w.Body.String(), e.a.TenantID) {
		t.Errorf("admin list exposes memory content or tenant ids: %s", w.Body)
	}
}

func TestHostedSignupsClosedByDefault(t *testing.T) {
	e := newHostedEnv(t, 0)
	if w := e.do("", "POST", "/api/waitlist", `{"email":"cat@example.com"}`); w.Code != http.StatusForbidden {
		t.Fatalf("closed waitlist accepted a request: %d %s", w.Code, w.Body)
	}
	if w := e.do("", "GET", "/api/session", ""); !strings.Contains(w.Body.String(), `"signups":false`) {
		t.Fatalf("session: %s", w.Body)
	}
	var wl []accounts.WaitlistEntry
	_ = json.Unmarshal(e.do(e.admin, "GET", "/api/admin/waitlist", "").Body.Bytes(), &wl)
	if len(wl) != 0 {
		t.Fatalf("waitlist = %+v", wl)
	}
}

func TestHostedWaitlistToLogin(t *testing.T) {
	e := newHostedEnv(t, 0)
	e.cfg.OpenSignups = true
	if w := e.do("", "POST", "/api/waitlist", `{"email":"cat@example.com","note":"hi"}`); w.Code != 200 {
		t.Fatalf("waitlist: %d %s", w.Code, w.Body)
	}
	if w := e.do("", "POST", "/api/waitlist", `{"email":"bob@example.com"}`); w.Code != 200 {
		t.Fatalf("existing account must look the same: %d", w.Code)
	}
	if w := e.do("", "POST", "/api/waitlist", `{"email":"bot@example.com","website":"spam"}`); w.Code != 200 {
		t.Fatalf("honeypot: %d", w.Code)
	}
	var wl []accounts.WaitlistEntry
	_ = json.Unmarshal(e.do(e.admin, "GET", "/api/admin/waitlist", "").Body.Bytes(), &wl)
	if len(wl) != 1 || wl[0].Email != "cat@example.com" {
		t.Fatalf("waitlist = %+v", wl)
	}
	w := e.do(e.admin, "POST", fmt.Sprintf("/api/admin/waitlist/%d/approve", wl[0].ID), "")
	var ap struct{ Link string }
	_ = json.Unmarshal(w.Body.Bytes(), &ap)
	if !strings.HasPrefix(ap.Link, "https://memport.example.com/welcome#") {
		t.Fatalf("approve: %s", w.Body)
	}
	token := strings.SplitN(ap.Link, "#", 2)[1]
	if w := e.do("", "POST", "/api/link/info", fmt.Sprintf(`{"token":%q}`, token)); !strings.Contains(w.Body.String(), "cat@example.com") {
		t.Fatalf("link info: %s", w.Body)
	}
	w = e.do("", "POST", "/api/link/redeem", fmt.Sprintf(`{"token":%q,"password":%q}`, token, testPW))
	if w.Code != 200 {
		t.Fatalf("redeem: %d %s", w.Code, w.Body)
	}
	var cookie string
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			cookie = c.Value
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
				t.Error("session cookie flags")
			}
		}
	}
	if w := e.do(cookie, "GET", "/api/account", ""); !strings.Contains(w.Body.String(), "cat@example.com") {
		t.Fatalf("new account session: %s", w.Body)
	}
	if w := e.do("", "POST", "/api/link/redeem", fmt.Sprintf(`{"token":%q,"password":%q}`, token, testPW)); w.Code != 404 {
		t.Errorf("link reused: %d", w.Code)
	}
}

func hostedLogin(e *hostedEnv, email, pw string) *httptest.ResponseRecorder {
	form := url.Values{"email": {email}, "password": {pw}}.Encode()
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	return w
}

func TestHostedLogin(t *testing.T) {
	e := newHostedEnv(t, 0)
	ok := hostedLogin(e, "bob@example.com", testPW)
	if ok.Code != 303 || ok.Header().Get("Location") != "/app" || len(ok.Result().Cookies()) == 0 {
		t.Fatalf("login: %d %v", ok.Code, ok.Header())
	}
	wrong := hostedLogin(e, "bob@example.com", "wrong password!!")
	nobody := hostedLogin(e, "nobody@example.com", testPW)
	if wrong.Header().Get("Location") != nobody.Header().Get("Location") {
		t.Errorf("unknown email distinguishable: %q vs %q", wrong.Header().Get("Location"), nobody.Header().Get("Location"))
	}
	for i := 0; i < loginFailsPerIP; i++ {
		hostedLogin(e, "bob@example.com", "wrong password!!")
	}
	if loc := hostedLogin(e, "bob@example.com", testPW).Header().Get("Location"); !strings.Contains(loc, "locked") {
		t.Errorf("no lockout after repeated failures: %s", loc)
	}
	// logout ends the server-side session, not just the cookie
	if w := e.do(e.cb, "POST", "/logout", ""); w.Code != 303 {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := e.do(e.cb, "GET", "/api/stats", ""); w.Code != 401 {
		t.Errorf("session still valid after logout: %d", w.Code)
	}
}

func TestHostedQuotaAndDelete(t *testing.T) {
	e := newHostedEnv(t, 1)             // 1 byte: everyone is over once their memory exists
	e.do(e.cb, "GET", "/api/stats", "") // opens B's memory, creating its files
	if w := e.do(e.cb, "POST", "/api/remember", `{"text":"over quota note here"}`); w.Code != http.StatusInsufficientStorage {
		t.Errorf("write over quota -> %d", w.Code)
	}
	if w := e.do(e.cb, "POST", "/api/capture", `{"paused":true}`); w.Code != 200 {
		t.Errorf("pausing over quota -> %d", w.Code)
	}
	if w := e.do(e.cb, "GET", "/api/export?download=0", ""); w.Code != 200 {
		t.Errorf("export over quota -> %d", w.Code)
	}

	if w := e.do(e.cb, "POST", "/api/account/delete", `{"password":"wrong password!!"}`); w.Code != 403 {
		t.Errorf("delete with wrong password -> %d", w.Code)
	}
	root := filepath.Join(e.dir, "tenants", e.b.TenantID)
	if w := e.do(e.cb, "POST", "/api/account/delete", fmt.Sprintf(`{"password":%q}`, testPW)); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("tenant dir still there: %v", err)
	}
	if w := e.do(e.cb, "GET", "/api/stats", ""); w.Code != 401 {
		t.Errorf("deleted account still logged in: %d", w.Code)
	}
	if w := e.do(e.ca, "GET", "/api/stats", ""); w.Code != 200 {
		t.Errorf("other tenant broken by the delete: %d", w.Code)
	}
}

func TestHostedRefusesCrossOriginWrites(t *testing.T) {
	e := newHostedEnv(t, 0)
	req := httptest.NewRequest("POST", "/api/remember", strings.NewReader(`{"text":"x"}`))
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: e.cb})
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Errorf("cross-origin write -> %d", w.Code)
	}
}

func TestLinkPreviewImageIsPublic(t *testing.T) {
	check := func(name string, h http.Handler) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/og.png", nil))
		if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Body.Len() < 1000 {
			t.Errorf("%s: GET /og.png -> %d %q (%d bytes)", name, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
		w = httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		for _, tag := range []string{`property="og:image" content="https://`, `og:image:width" content="1200"`, `name="twitter:card" content="summary_large_image"`} {
			if !strings.Contains(w.Body.String(), tag) {
				t.Errorf("%s: landing page missing %s", name, tag)
			}
		}
	}
	check("hosted", newHostedEnv(t, 0).h)
	h, err := NewHandler(newTestMem(t), &Auth{PasswordHash: mustHash(t)})
	if err != nil {
		t.Fatal(err)
	}
	check("password login", h)
	check("local", NewMux(newTestMem(t)))
}

func mustHash(t *testing.T) string {
	t.Helper()
	h, err := HashPassword(testPW)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// Every same-site file the landing page loads or links to must reach a
// logged-out visitor in hosted mode, not the login redirect.
func TestHostedLandingAssetsArePublic(t *testing.T) {
	e := newHostedEnv(t, 0)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	page := w.Body.String()
	re := regexp.MustCompile(`(?:src|href|poster)="(/[^"#?]*)"`)
	seen := 0
	for _, m := range re.FindAllStringSubmatch(page, -1) {
		p := m[1]
		if p == "/" || p == "/app" || p == "/login" {
			continue
		}
		seen++
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 200 {
			t.Errorf("logged out: GET %s -> %d (location %q)", p, w.Code, w.Header().Get("Location"))
		}
	}
	if seen < 6 {
		t.Errorf("only %d landing assets found; the pattern no longer matches the page", seen)
	}
}
