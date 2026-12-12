// Optional password login for memport-web, for running it somewhere
// other than your own laptop (e.g. behind a reverse proxy on a
// server). Off by default: on 127.0.0.1 the OS user boundary is the
// auth. When on, everything is private by default; only the public
// landing page, its assets, the login page and /healthz are served
// without a session.
//
// No dependencies beyond the standard library: PBKDF2-SHA256 for the
// password hash, HMAC-SHA256 signed cookies for sessions.
package webapi

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookie   = "memport_session"
	hashScheme      = "pbkdf2-sha256"
	hashIterations  = 600_000 // OWASP 2023 guidance for PBKDF2-HMAC-SHA256
	hashSaltBytes   = 16
	hashKeyBytes    = 32
	maxFailures     = 5
	failureWindow   = 15 * time.Minute
	defaultTTL      = 30 * 24 * time.Hour
	maxLoginBodyLen = 4 << 10
)

// HashPassword returns an encoded hash for Auth.PasswordHash:
// pbkdf2-sha256$<iterations>$<salt b64>$<key b64>.
func HashPassword(password string) (string, error) {
	if len(password) < 12 {
		return "", errors.New("password must be at least 12 characters")
	}
	salt := make([]byte, hashSaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, hashIterations, hashKeyBytes)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", hashScheme, hashIterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// ValidatePasswordHash checks that an encoded hash is well formed, so
// a typo in the config fails at startup rather than at first login.
func ValidatePasswordHash(encoded string) error {
	_, _, _, err := parseHash(encoded)
	return err
}

func parseHash(encoded string) (iter int, salt, key []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != hashScheme {
		return 0, nil, nil, fmt.Errorf("password hash must look like %s$<iter>$<salt>$<key> (make one with: memport-web hash-password)", hashScheme)
	}
	iter, err = strconv.Atoi(parts[1])
	if err != nil || iter < 100_000 {
		return 0, nil, nil, errors.New("password hash: bad or too-low iteration count")
	}
	enc := base64.RawStdEncoding
	if salt, err = enc.DecodeString(parts[2]); err != nil {
		return 0, nil, nil, errors.New("password hash: bad salt encoding")
	}
	if key, err = enc.DecodeString(parts[3]); err != nil || len(key) == 0 {
		return 0, nil, nil, errors.New("password hash: bad key encoding")
	}
	return iter, salt, key, nil
}

func verifyPassword(encoded, password string) bool {
	iter, salt, want, err := parseHash(encoded)
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// Auth configures the login gate. A nil *Auth means no auth.
type Auth struct {
	PasswordHash string        // from HashPassword
	SessionKey   []byte        // HMAC key for session cookies; random if empty (sessions end on restart)
	SessionTTL   time.Duration // default 30 days
	// SecureCookies marks the session cookie Secure (HTTPS only). Set
	// it whenever a TLS-terminating proxy sits in front.
	SecureCookies bool
	// TrustProxy takes the client IP for login throttling from the
	// last X-Forwarded-For hop. Only set it when memport-web is
	// reachable solely through that proxy.
	TrustProxy bool

	mu       sync.Mutex
	failures map[string][]time.Time
	now      func() time.Time
}

func (a *Auth) init() error {
	if err := ValidatePasswordHash(a.PasswordHash); err != nil {
		return err
	}
	if len(a.SessionKey) == 0 {
		a.SessionKey = make([]byte, 32)
		if _, err := rand.Read(a.SessionKey); err != nil {
			return err
		}
	}
	if a.SessionTTL == 0 {
		a.SessionTTL = defaultTTL
	}
	if a.now == nil {
		a.now = time.Now
	}
	a.failures = map[string][]time.Time{}
	return nil
}

// sign binds the session to the current password hash, so changing
// the password logs every existing session out.
func (a *Auth) sign(expiry int64) string {
	mac := hmac.New(sha256.New, a.SessionKey)
	fmt.Fprintf(mac, "v1|%d|%s", expiry, a.PasswordHash)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Auth) newSessionValue() (string, time.Time) {
	exp := a.now().Add(a.SessionTTL)
	return fmt.Sprintf("%d.%s", exp.Unix(), a.sign(exp.Unix())), exp
}

func (a *Auth) validSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	expStr, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || a.now().Unix() >= exp {
		return false
	}
	return hmac.Equal([]byte(sig), []byte(a.sign(exp)))
}

func (a *Auth) clientIP(r *http.Request) string {
	if a.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			hops := strings.Split(xff, ",")
			return strings.TrimSpace(hops[len(hops)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// locked reports whether ip has used up its failed attempts.
func (a *Auth) locked(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cutoff := a.now().Add(-failureWindow)
	recent := a.failures[ip][:0]
	for _, t := range a.failures[ip] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	if len(recent) == 0 {
		delete(a.failures, ip)
	} else {
		a.failures[ip] = recent
	}
	return len(recent) >= maxFailures
}

func (a *Auth) recordFailure(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failures[ip] = append(a.failures[ip], a.now())
}

func (a *Auth) clearFailures(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.failures, ip)
}

// isPublic is the allowlist of what an anonymous visitor may load.
// Everything else (the app, its JS, the whole API) needs a session.
func isPublic(r *http.Request) bool {
	p := r.URL.Path
	switch p {
	case "/", "/index.html", "/landing.css", "/landing.js", "/styles.css", "/favicon.svg",
		"/login", "/login.js", "/healthz":
		return true
	}
	return strings.HasPrefix(p, "/fonts/") && !strings.Contains(p, "..")
}

// safeNext keeps the post-login redirect on this site.
func safeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		return "/app"
	}
	if u, err := url.Parse(next); err != nil || u.Host != "" || u.Scheme != "" {
		return "/app"
	}
	return next
}

// sameOrigin rejects cross-site state-changing requests. SameSite=Lax
// cookies already stop most of them; this is the second lock.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // same-origin fetches from older browsers, curl
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host == r.Host
}

func (a *Auth) setCookie(w http.ResponseWriter, value string, expires time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   a.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

func (a *Auth) handleLogin(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	back := func(code string) {
		http.Redirect(w, r, "/login?"+url.Values{"error": {code}, "next": {next}}.Encode(), http.StatusSeeOther)
	}
	if !sameOrigin(r) {
		http.Error(w, "cross-origin login refused", http.StatusForbidden)
		return
	}
	ip := a.clientIP(r)
	if a.locked(ip) {
		back("locked")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBodyLen)
	if err := r.ParseForm(); err != nil {
		back("bad")
		return
	}
	if r.PostForm.Get("next") != "" {
		next = safeNext(r.PostForm.Get("next"))
	}
	if !verifyPassword(a.PasswordHash, r.PostForm.Get("password")) {
		a.recordFailure(ip)
		back("bad")
		return
	}
	a.clearFailures(ip)
	value, exp := a.newSessionValue()
	a.setCookie(w, value, exp, int(a.SessionTTL.Seconds()))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (a *Auth) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "cross-origin logout refused", http.StatusForbidden)
		return
	}
	a.setCookie(w, "", time.Unix(0, 0), -1)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// wrap gates next behind a session.
func (a *Auth) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isPublic(r) || a.validSession(r) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "login required"})
			return
		}
		http.Redirect(w, r, "/login?"+url.Values{"next": {r.URL.RequestURI()}}.Encode(), http.StatusSeeOther)
	})
}
