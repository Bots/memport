package webapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGoogle plays Google's token endpoint: it checks the client
// secret and the PKCE verifier against the challenge from the
// authorization request, then returns an ID token with the claims the
// test chose for that code.
type fakeGoogle struct {
	srv *httptest.Server
	mu  sync.Mutex
	// per code: the claims to return
	claims map[string]map[string]any
	// per code: the challenge the browser was sent with
	challenge map[string]string
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	f := &fakeGoogle{claims: map[string]map[string]any{}, challenge: map[string]string{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		code := r.PostForm.Get("code")
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("client_secret") != "test-secret" || r.PostForm.Get("client_id") != "test-client" ||
			r.PostForm.Get("redirect_uri") != "https://memport.example.com/auth/google/callback" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge[code] || f.claims[code] == nil {
			http.Error(w, `{"error":"invalid_grant"}`, 400)
			return
		}
		payload, _ := json.Marshal(f.claims[code])
		delete(f.claims, code) // codes are single-use
		jwt := "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
		json.NewEncoder(w).Encode(map[string]string{"id_token": jwt})
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newGoogleEnv(t *testing.T) (*hostedEnv, *fakeGoogle) {
	e := newHostedEnv(t, 0)
	f := newFakeGoogle(t)
	e.cfg.Google = &Google{ClientID: "test-client", ClientSecret: "test-secret", AuthURL: "https://accounts.example/auth", TokenURL: f.srv.URL}
	h, err := NewHosted(e.cfg)
	if err != nil {
		t.Fatal(err)
	}
	e.h = h
	return e, f
}

// googleLogin runs the browser's side of the flow. claims(nonce)
// builds what Google would put in the ID token. It returns the
// callback response.
func (e *hostedEnv) googleLogin(f *fakeGoogle, next string, claims func(nonce string) map[string]any) *httptest.ResponseRecorder {
	e.t.Helper()
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", "/auth/google?"+url.Values{"next": {next}}.Encode(), nil))
	if w.Code != http.StatusFound {
		e.t.Fatalf("start: %d", w.Code)
	}
	loc, _ := url.Parse(w.Header().Get("Location"))
	q := loc.Query()
	if loc.Host != "accounts.example" || q.Get("code_challenge_method") != "S256" || q.Get("scope") != "openid email" {
		e.t.Fatalf("auth redirect %s", loc)
	}
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == oauthCookie {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.Value != q.Get("state") {
		e.t.Fatalf("oauth cookie %+v", cookie)
	}
	code := "code-" + q.Get("state")[:8]
	f.mu.Lock()
	f.challenge[code] = q.Get("code_challenge")
	f.claims[code] = claims(q.Get("nonce"))
	f.mu.Unlock()

	req := httptest.NewRequest("GET", "/auth/google/callback?"+url.Values{"state": {q.Get("state")}, "code": {code}}.Encode(), nil)
	req.AddCookie(cookie)
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	return w
}

func googleClaims(sub, email string) func(string) map[string]any {
	return func(nonce string) map[string]any {
		return map[string]any{"iss": "https://accounts.google.com", "aud": "test-client", "sub": sub,
			"email": email, "email_verified": true, "nonce": nonce, "exp": time.Now().Add(time.Hour).Unix()}
	}
}

func sessionCookieFrom(w *httptest.ResponseRecorder) string {
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

func loginError(w *httptest.ResponseRecorder) string {
	loc, _ := url.Parse(w.Header().Get("Location"))
	return loc.Query().Get("error")
}

func TestGoogleSignIn(t *testing.T) {
	e, f := newGoogleEnv(t)

	// /api/session advertises it; it's reachable without a login
	if w := e.do("", "GET", "/api/session", ""); !strings.Contains(w.Body.String(), `"google":true`) {
		t.Fatalf("session: %s", w.Body)
	}

	// an existing account signs in, and lands where it was going
	w := e.googleLogin(f, "/app#/account", googleClaims("g-bob", "Bob@Example.com"))
	tok := sessionCookieFrom(w)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/app#/account" || tok == "" {
		t.Fatalf("bob: %d %s err=%s", w.Code, w.Header().Get("Location"), loginError(w))
	}
	if s := e.do(tok, "GET", "/api/session", ""); !strings.Contains(s.Body.String(), `"email":"bob@example.com"`) {
		t.Fatalf("session after google: %s", s.Body)
	}
	if m := e.do(tok, "GET", "/api/memories", ""); m.Code != 200 {
		t.Fatalf("bob's memory: %d", m.Code)
	}

	// once linked, the Google account is the identity: a new address at Google still works
	if w := e.googleLogin(f, "/app", googleClaims("g-bob", "bob.new@example.com")); sessionCookieFrom(w) == "" {
		t.Errorf("linked account with changed email: err=%s", loginError(w))
	}

	for name, c := range map[string]struct {
		claims func(string) map[string]any
		want   string
	}{
		"no account for that address":          {googleClaims("g-eve", "eve@example.com"), "google_noaccount"},
		"another Google account, same address": {googleClaims("g-mallory", "bob@example.com"), "google_mismatch"},
		"unverified email": {func(n string) map[string]any {
			c := googleClaims("g-alice", "alice@example.com")(n)
			c["email_verified"] = false
			return c
		}, "google_failed"},
		"token for another app": {func(n string) map[string]any {
			c := googleClaims("g-alice", "alice@example.com")(n)
			c["aud"] = "someone-else"
			return c
		}, "google_failed"},
		"wrong issuer": {func(n string) map[string]any {
			c := googleClaims("g-alice", "alice@example.com")(n)
			c["iss"] = "https://evil.example"
			return c
		}, "google_failed"},
		"expired": {func(n string) map[string]any {
			c := googleClaims("g-alice", "alice@example.com")(n)
			c["exp"] = time.Now().Add(-time.Minute).Unix()
			return c
		}, "google_failed"},
		"nonce from another flow": {func(string) map[string]any { return googleClaims("g-alice", "alice@example.com")("other") }, "google_failed"},
	} {
		w := e.googleLogin(f, "/app", c.claims)
		if sessionCookieFrom(w) != "" || loginError(w) != c.want {
			t.Errorf("%s: session=%v error=%q, want %q", name, sessionCookieFrom(w) != "", loginError(w), c.want)
		}
	}

	// the failed attempts above didn't link alice to anything
	if w := e.googleLogin(f, "/app", googleClaims("g-alice", "alice@example.com")); sessionCookieFrom(w) == "" {
		t.Errorf("alice after failed attempts: err=%s", loginError(w))
	}

	// an outside "next" can't turn sign-in into a redirect elsewhere
	if w := e.googleLogin(f, "//evil.example/x", googleClaims("g-alice", "alice@example.com")); w.Header().Get("Location") != "/app" {
		t.Errorf("open redirect: %s", w.Header().Get("Location"))
	}
}

func TestGoogleCallbackNeedsItsOwnBrowserAndOneUse(t *testing.T) {
	e, f := newGoogleEnv(t)
	// start a flow, then replay the callback without the cookie (another browser)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", "/auth/google", nil))
	loc, _ := url.Parse(w.Header().Get("Location"))
	state := loc.Query().Get("state")
	cookie := w.Result().Cookies()[0]
	f.mu.Lock()
	f.challenge["c1"] = loc.Query().Get("code_challenge")
	f.claims["c1"] = googleClaims("g-bob", "bob@example.com")(loc.Query().Get("nonce"))
	f.mu.Unlock()

	cb := func(withCookie bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/auth/google/callback?state="+state+"&code=c1", nil)
		if withCookie {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, req)
		return w
	}
	if w := cb(false); sessionCookieFrom(w) != "" || loginError(w) != "google_failed" {
		t.Fatalf("callback without the flow's cookie: error=%q", loginError(w))
	}
	// the real browser can still finish, once
	if w := cb(true); sessionCookieFrom(w) == "" {
		t.Fatalf("own browser: error=%q", loginError(w))
	}
	if w := cb(true); sessionCookieFrom(w) != "" || loginError(w) != "google_failed" {
		t.Fatal("the same callback worked twice")
	}

	// Google reports the user cancelled
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", "/auth/google", nil))
	loc, _ = url.Parse(w.Header().Get("Location"))
	req := httptest.NewRequest("GET", "/auth/google/callback?state="+loc.Query().Get("state")+"&error=access_denied", nil)
	req.AddCookie(w.Result().Cookies()[0])
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	if loginError(w) != "google_cancelled" {
		t.Fatalf("cancel: %q", loginError(w))
	}
}

func TestGoogleOffByDefault(t *testing.T) {
	e := newHostedEnv(t, 0)
	if w := e.do("", "GET", "/auth/google", ""); w.Code == http.StatusFound {
		t.Fatal("Google sign-in reachable without configuration")
	}
	if w := e.do("", "GET", "/api/session", ""); !strings.Contains(w.Body.String(), `"google":false`) {
		t.Fatalf("session: %s", w.Body)
	}
}
