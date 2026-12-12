package webapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const testPassword = "correct horse battery staple"

func newAuthServer(t *testing.T) (http.Handler, *Auth) {
	t.Helper()
	hash, err := HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	a := &Auth{PasswordHash: hash}
	h, err := NewHandler(newTestMem(t), a)
	if err != nil {
		t.Fatal(err)
	}
	return h, a
}

func login(t *testing.T, h http.Handler, password string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"password": {password}, "next": {"/app"}}
	req := httptest.NewRequest("POST", "/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func sessionFrom(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			return c
		}
	}
	t.Fatalf("no session cookie set; status %d, location %q", w.Code, w.Header().Get("Location"))
	return nil
}

func TestHashPasswordRoundTrip(t *testing.T) {
	h, err := HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if !verifyPassword(h, testPassword) || verifyPassword(h, "wrong password here") {
		t.Fatal("verifyPassword does not match HashPassword")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("expected short passwords to be refused")
	}
	if ValidatePasswordHash("plaintext") == nil {
		t.Fatal("expected a malformed hash to be rejected")
	}
}

func TestAuthPublicPagesStayPublic(t *testing.T) {
	h, _ := newAuthServer(t)
	for _, p := range []string{"/", "/styles.css", "/landing.css", "/landing.js", "/favicon.svg", "/fonts/SpaceGrotesk-Variable.woff2", "/login", "/login.js", "/healthz"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != 200 {
			t.Errorf("%s: status %d, want 200 without a session", p, w.Code)
		}
	}
}

func TestAuthPrivateByDefault(t *testing.T) {
	h, _ := newAuthServer(t)
	for _, p := range []string{"/app", "/app.js", "/app.html", "/recall", "/fonts/../app.js"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
			t.Errorf("%s: status %d location %q, want redirect to /login", p, w.Code, w.Header().Get("Location"))
		}
	}
	for _, p := range []string{"/api/stats", "/api/facts", "/api/export", "/api/wiki/pages", "/api/recall?q=x"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", p, nil))
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", p, w.Code)
		}
	}
	body := bytes.NewReader([]byte(`{"text":"sneaky"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/remember", body))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("POST /api/remember: status %d, want 401", w.Code)
	}
}

func TestAuthLoginFlow(t *testing.T) {
	h, _ := newAuthServer(t)

	w := login(t, h, "wrong password!!")
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "error=bad") {
		t.Fatalf("bad password: status %d location %q", w.Code, w.Header().Get("Location"))
	}

	w = login(t, h, testPassword)
	if w.Header().Get("Location") != "/app" {
		t.Fatalf("good password: location %q, want /app", w.Header().Get("Location"))
	}
	c := sessionFrom(t, w)
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie should be HttpOnly + SameSite=Lax, got %+v", c)
	}

	req := httptest.NewRequest("GET", "/api/stats", nil)
	req.AddCookie(c)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("with session: status %d", w.Code)
	}

	// A tampered cookie is no session.
	bad := *c
	bad.Value = c.Value[:len(c.Value)-2] + "xx"
	req = httptest.NewRequest("GET", "/api/stats", nil)
	req.AddCookie(&bad)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("tampered cookie: status %d, want 401", w.Code)
	}
}

func TestAuthSessionExpires(t *testing.T) {
	h, a := newAuthServer(t)
	c := sessionFrom(t, login(t, h, testPassword))
	a.now = func() time.Time { return time.Now().Add(a.SessionTTL + time.Minute) }
	req := httptest.NewRequest("GET", "/api/stats", nil)
	req.AddCookie(c)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expired session: status %d, want 401", w.Code)
	}
}

func TestAuthLockout(t *testing.T) {
	h, _ := newAuthServer(t)
	for i := 0; i < maxFailures; i++ {
		login(t, h, "wrong password!!")
	}
	w := login(t, h, testPassword)
	if !strings.Contains(w.Header().Get("Location"), "error=locked") {
		t.Fatalf("expected lockout after %d failures, got location %q", maxFailures, w.Header().Get("Location"))
	}
}

func TestSafeNext(t *testing.T) {
	cases := map[string]string{
		"":                     "/app",
		"/app#/facts":          "/app#/facts",
		"//evil.example":       "/app",
		"https://evil.example": "/app",
		"/\\evil.example":      "/app",
		"javascript:alert(1)":  "/app",
	}
	for in, want := range cases {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCrossOriginWritesRefused(t *testing.T) {
	// with no auth (local default) ...
	h := NewMux(newTestMem(t))
	req := httptest.NewRequest("POST", "/api/remember", strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("no-auth cross-origin POST: status %d, want 403", w.Code)
	}

	// ... and with a valid session.
	ha, _ := newAuthServer(t)
	c := sessionFrom(t, login(t, ha, testPassword))
	req = httptest.NewRequest("POST", "/api/remember", strings.NewReader(`{"text":"hi"}`))
	req.Header.Set("Origin", "https://evil.example")
	req.AddCookie(c)
	w = httptest.NewRecorder()
	ha.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("authed cross-origin POST: status %d, want 403", w.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := NewMux(newTestMem(t))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing security headers: %v", w.Header())
	}
}
