// Hosted (multi-tenant) mode for memport-web: many accounts, each
// with its own memport root under <data>/tenants/<tenant-id>/.
//
// Isolation rules this file keeps:
//   - A tenant comes only from the request's session, never from a
//     URL, body or header. App handlers receive that tenant's memory
//     as a parameter (see registerTenantRoutes) and nothing else.
//   - Nothing is reachable without a session except the landing page,
//     its assets, login, the waitlist form and set-password links.
//   - Admin endpoints show accounts and sizes, never memory contents.
//   - Answers never reveal whether an email has an account.
package webapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Bots/memport/internal/accounts"
	"github.com/Bots/memport/internal/tenants"
)

// Hosted configures multi-tenant mode.
type Hosted struct {
	Accounts *accounts.Store
	Pool     *tenants.Pool
	// QuotaBytes caps each tenant's directory; writes are refused past
	// it (reads, export, forget and delete keep working). 0 = no cap.
	QuotaBytes int64
	// BaseURL builds invite/reset links, e.g. https://memport.botsone.dev
	BaseURL       string
	SecureCookies bool
	TrustProxy    bool
	SessionTTL    time.Duration
	// LinkTTL is how long invite and reset links work (default 7 days).
	LinkTTL time.Duration
	// Google enables "Continue with Google"; nil turns it off.
	Google *Google
	// OpenSignups lets visitors ask for an account (the waitlist form).
	// Off by default: accounts then come only from an admin (add-user).
	OpenSignups bool

	lim *limiter
	now func() time.Time
}

const (
	loginFailsPerIP      = 5
	loginFailsPerAccount = 10
	waitlistPerIP        = 5
	linkFailsPerIP       = 10
	maxJSONBody          = 1 << 20
)

// NewHosted builds the multi-tenant handler.
func NewHosted(h *Hosted) (http.Handler, error) {
	if h.Accounts == nil || h.Pool == nil {
		return nil, errors.New("webapi: hosted mode needs Accounts and Pool")
	}
	if _, err := url.Parse(h.BaseURL); err != nil || !strings.HasPrefix(h.BaseURL, "http") {
		return nil, errors.New("webapi: hosted mode needs a BaseURL like https://memport.example.com")
	}
	h.BaseURL = strings.TrimRight(h.BaseURL, "/")
	if h.SessionTTL == 0 {
		h.SessionTTL = defaultTTL
	}
	if h.LinkTTL == 0 {
		h.LinkTTL = 7 * 24 * time.Hour
	}
	h.lim = newLimiter()
	if h.now == nil {
		h.now = time.Now
	}

	mux := http.NewServeMux()
	registerTenantRoutes(mux, h.resolve, h.quotaGuard)

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /api/session", h.handleSession)
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		if u := h.user(r); u != nil {
			http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusSeeOther)
			return
		}
		serveStaticFile(w, r, "login.html")
	})
	mux.HandleFunc("POST /login", h.handleLogin)
	mux.HandleFunc("POST /logout", h.handleLogout)
	mux.HandleFunc("GET /welcome", func(w http.ResponseWriter, r *http.Request) {
		serveStaticFile(w, r, "welcome.html")
	})
	mux.HandleFunc("POST /api/waitlist", h.handleWaitlist)
	mux.HandleFunc("POST /api/link/info", h.handleLinkInfo)
	mux.HandleFunc("POST /api/link/redeem", h.handleLinkRedeem)

	if h.Google != nil {
		if h.Google.ClientID == "" || h.Google.ClientSecret == "" {
			return nil, errors.New("webapi: Google sign-in needs a client id and secret")
		}
		mux.HandleFunc("GET /auth/google", h.handleGoogleStart)
		mux.HandleFunc("GET /auth/google/callback", h.handleGoogleCallback)
	}
	mux.HandleFunc("GET /api/account", h.withUser(h.handleAccount))
	mux.HandleFunc("POST /api/account/password", h.withUser(h.handlePassword))
	mux.HandleFunc("POST /api/account/logout-all", h.withUser(h.handleLogoutAll))
	mux.HandleFunc("POST /api/account/delete", h.withUser(h.handleDeleteAccount))
	mux.HandleFunc("GET /api/account/tokens", h.withUser(h.handleTokens))
	mux.HandleFunc("POST /api/account/tokens", h.withUser(h.handleNewToken))
	mux.HandleFunc("DELETE /api/account/tokens/{id}", h.withUser(h.handleRevokeToken))

	mux.HandleFunc("GET /api/admin/waitlist", h.withAdmin(h.handleAdminWaitlist))
	mux.HandleFunc("POST /api/admin/waitlist/{id}/approve", h.withAdmin(h.handleAdminApprove))
	mux.HandleFunc("POST /api/admin/waitlist/{id}/decline", h.withAdmin(h.handleAdminDecline))
	mux.HandleFunc("GET /api/admin/users", h.withAdmin(h.handleAdminUsers))
	mux.HandleFunc("POST /api/admin/users/{id}/reset-link", h.withAdmin(h.handleAdminResetLink))

	mux.Handle("/", StaticHandler())

	return securityHeaders(h.gate(mux)), nil
}

// isPublicHosted: what an anonymous visitor may load in hosted mode.
func isPublicHosted(r *http.Request) bool {
	if isPublic(r) {
		return true
	}
	switch r.URL.Path {
	case "/auth/google", "/auth/google/callback", "/welcome", "/welcome.js", "/api/session", "/api/waitlist", "/api/link/info", "/api/link/redeem", "/logout":
		return true
	}
	return false
}

// gate: same-origin check on every write, a body size cap, and a
// session for everything that isn't public.
func (h *Hosted) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasBearer(r) {
			h.gateToken(next, w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !sameOrigin(r) {
				http.Error(w, "cross-origin request refused", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
		}
		if isPublicHosted(r) || h.user(r) != nil {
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

// gateToken handles requests that carry an API token. They need no
// same-origin check (a browser never adds the header cross-site
// without CORS, which is off), and cookies on them are ignored, so a
// token request can never act as the browser session. Tokens reach
// only memory endpoints, and resolve applies the token's scope.
func (h *Hosted) gateToken(next http.Handler, w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r, h.TrustProxy)
	if h.lim.over("token-ip:"+ip, 20, 15*time.Minute) {
		writeErr(w, http.StatusTooManyRequests, errors.New("too many bad tokens; try again later"))
		return
	}
	if _, _, err := h.Accounts.TokenUser(bearer(r)); err != nil {
		h.lim.add("token-ip:" + ip)
		writeErr(w, http.StatusUnauthorized, errors.New("invalid or revoked token"))
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/api/account") || strings.HasPrefix(r.URL.Path, "/api/admin") {
		writeErr(w, http.StatusForbidden, errors.New("API tokens can only reach memory endpoints"))
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	}
	next.ServeHTTP(w, r)
}

func hasBearer(r *http.Request) bool { return r.Header.Get("Authorization") != "" }

func bearer(r *http.Request) string {
	v := r.Header.Get("Authorization")
	if len(v) > 7 && strings.EqualFold(v[:7], "bearer ") {
		return strings.TrimSpace(v[7:])
	}
	return ""
}

// captureScopeRoutes: all a "capture" token may do (what hooks need).
var captureScopeRoutes = map[string]bool{
	"POST /api/hook/capture": true,
	"POST /api/hook/recall":  true,
}

// principal is whose memory a request acts on: the bearer token's
// account when the request has an Authorization header (cookies are
// then ignored), else the session's. scope is "" for sessions.
func (h *Hosted) principal(r *http.Request) (*accounts.User, string) {
	if hasBearer(r) {
		u, scope, err := h.Accounts.TokenUser(bearer(r))
		if err != nil {
			return nil, ""
		}
		return u, scope
	}
	return h.user(r), ""
}

// user returns the logged-in account, or nil (one indexed lookup).
// Session only: account and admin endpoints never accept a token.
func (h *Hosted) user(r *http.Request) *accounts.User {
	if hasBearer(r) {
		return nil
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	u, err := h.Accounts.SessionUser(c.Value)
	if err != nil {
		return nil
	}
	return u
}

func (h *Hosted) resolve(r *http.Request) (*Tenant, func(), int, error) {
	u, scope := h.principal(r)
	if u == nil {
		return nil, nil, http.StatusUnauthorized, errors.New("login required")
	}
	if scope == accounts.ScopeCapture && !captureScopeRoutes[r.Pattern] {
		return nil, nil, http.StatusForbidden, errors.New("this token can only capture and recall; use a full token")
	}
	mem, release, err := h.Pool.Acquire(u.TenantID)
	if err != nil {
		return nil, nil, http.StatusInternalServerError, errors.New("couldn't open your memory")
	}
	actor := "web"
	if hasBearer(r) {
		actor = "token " + strconv.Quote(h.Accounts.TokenName(bearer(r)))
	}
	return &Tenant{Mem: mem, Hosted: true, Actor: actor}, release, 0, nil
}

// quotaGuard refuses writes past the quota. Deleting is always
// allowed, and so is pausing capture.
func (h *Hosted) quotaGuard(r *http.Request, t *Tenant) (int, error) {
	if r.Method != http.MethodPost || r.URL.Path == "/api/capture" || h.QuotaBytes <= 0 {
		return 0, nil
	}
	u, _ := h.principal(r)
	if u == nil {
		return http.StatusUnauthorized, errors.New("login required")
	}
	used, err := h.Pool.Usage(u.TenantID)
	if err != nil {
		return http.StatusInternalServerError, errors.New("couldn't check storage use")
	}
	if used >= h.QuotaBytes {
		return http.StatusInsufficientStorage, fmt.Errorf("storage quota reached (%d MB). Forget or export something to make room", h.QuotaBytes>>20)
	}
	h.Pool.Touched(u.TenantID)
	return 0, nil
}

func (h *Hosted) withUser(fn func(w http.ResponseWriter, r *http.Request, u *accounts.User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := h.user(r)
		if u == nil {
			writeErr(w, http.StatusUnauthorized, errors.New("login required"))
			return
		}
		fn(w, r, u)
	}
}

func (h *Hosted) withAdmin(fn func(w http.ResponseWriter, r *http.Request, u *accounts.User)) http.HandlerFunc {
	return h.withUser(func(w http.ResponseWriter, r *http.Request, u *accounts.User) {
		if !u.IsAdmin {
			writeErr(w, http.StatusNotFound, errors.New("not found"))
			return
		}
		fn(w, r, u)
	})
}

func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxJSONBody))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func (h *Hosted) setCookie(w http.ResponseWriter, value string, expires time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", Expires: expires, MaxAge: maxAge,
		HttpOnly: true, Secure: h.SecureCookies, SameSite: http.SameSiteLaxMode,
	})
}

func (h *Hosted) startSession(w http.ResponseWriter, u *accounts.User) error {
	token, exp, err := h.Accounts.NewSession(u.ID, h.SessionTTL)
	if err != nil {
		return err
	}
	h.setCookie(w, token, exp, int(h.SessionTTL.Seconds()))
	return nil
}

func (h *Hosted) link(token string) string {
	// the token rides in the fragment, which browsers never send to
	// the server, so it can't land in a proxy's access log
	return h.BaseURL + "/welcome#" + token
}

// ---- public endpoints ---------------------------------------------

func (h *Hosted) handleSession(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"auth": true, "hosted": true, "logged_in": false, "google": h.Google != nil, "signups": h.OpenSignups}
	if u := h.user(r); u != nil {
		out["logged_in"] = true
		out["email"] = u.Email
		out["admin"] = u.IsAdmin
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hosted) handleLogin(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	back := func(code string) {
		http.Redirect(w, r, "/login?"+url.Values{"error": {code}, "next": {next}}.Encode(), http.StatusSeeOther)
	}
	if err := r.ParseForm(); err != nil {
		back("bad")
		return
	}
	if v := r.PostForm.Get("next"); v != "" {
		next = safeNext(v)
	}
	ipKey := "login-ip:" + clientIP(r, h.TrustProxy)
	email, _ := accounts.NormalizeEmail(r.PostForm.Get("email"))
	acctKey := "login-acct:" + email
	if h.lim.over(ipKey, loginFailsPerIP, failureWindow) || (email != "" && h.lim.over(acctKey, loginFailsPerAccount, time.Hour)) {
		back("locked")
		return
	}
	u, err := h.Accounts.Authenticate(r.PostForm.Get("email"), r.PostForm.Get("password"))
	if err != nil {
		h.lim.add(ipKey)
		if email != "" {
			h.lim.add(acctKey)
		}
		back("bad")
		return
	}
	h.lim.reset(ipKey)
	if err := h.startSession(w, u); err != nil {
		back("bad")
		return
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (h *Hosted) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = h.Accounts.EndSession(c.Value)
	}
	h.setCookie(w, "", time.Unix(0, 0), -1)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (h *Hosted) handleWaitlist(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email   string `json:"email"`
		Note    string `json:"note"`
		Website string `json:"website"` // honeypot: people never see this field
	}
	if !h.OpenSignups {
		writeErr(w, http.StatusForbidden, errors.New("this server isn't taking new accounts"))
		return
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return
	}
	key := "waitlist-ip:" + clientIP(r, h.TrustProxy)
	if h.lim.over(key, waitlistPerIP, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, errors.New("too many requests; try again later"))
		return
	}
	h.lim.add(key)
	if req.Website != "" {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	switch err := h.Accounts.JoinWaitlist(req.Email, req.Note); {
	case errors.Is(err, accounts.ErrBadEmail):
		writeErr(w, http.StatusBadRequest, err)
	case errors.Is(err, accounts.ErrWaitlistFull):
		writeErr(w, http.StatusServiceUnavailable, err)
	case err != nil:
		writeErr(w, http.StatusInternalServerError, errors.New("couldn't save that; try again"))
	default:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}
}

func (h *Hosted) linkLimited(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := "link-ip:" + clientIP(r, h.TrustProxy)
	if h.lim.over(key, linkFailsPerIP, failureWindow) {
		writeErr(w, http.StatusTooManyRequests, errors.New("too many attempts; try again later"))
		return key, true
	}
	return key, false
}

func (h *Hosted) handleLinkInfo(w http.ResponseWriter, r *http.Request) {
	key, limited := h.linkLimited(w, r)
	if limited {
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return
	}
	email, err := h.Accounts.LinkEmail(req.Token)
	if err != nil {
		h.lim.add(key)
		writeErr(w, http.StatusNotFound, accounts.ErrBadLink)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"email": email})
}

func (h *Hosted) handleLinkRedeem(w http.ResponseWriter, r *http.Request) {
	key, limited := h.linkLimited(w, r)
	if limited {
		return
	}
	var req struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return
	}
	u, err := h.Accounts.RedeemLink(req.Token, req.Password)
	if errors.Is(err, accounts.ErrBadLink) {
		h.lim.add(key)
		writeErr(w, http.StatusNotFound, err)
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err) // password rule messages
		return
	}
	if err := h.startSession(w, u); err != nil {
		writeErr(w, http.StatusInternalServerError, errors.New("password set; please log in"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- account ------------------------------------------------------

func (h *Hosted) handleAccount(w http.ResponseWriter, r *http.Request, u *accounts.User) {
	used, _ := h.Pool.Usage(u.TenantID)
	writeJSON(w, http.StatusOK, map[string]any{
		"email": u.Email, "admin": u.IsAdmin, "created": u.Created,
		"usage_bytes": used, "quota_bytes": h.QuotaBytes,
	})
}

func (h *Hosted) checkPassword(w http.ResponseWriter, r *http.Request, u *accounts.User, password string) bool {
	key := "login-acct:" + u.Email
	if h.lim.over(key, loginFailsPerAccount, time.Hour) {
		writeErr(w, http.StatusTooManyRequests, errors.New("too many wrong passwords; try again later"))
		return false
	}
	if _, err := h.Accounts.Authenticate(u.Email, password); err != nil {
		h.lim.add(key)
		writeErr(w, http.StatusForbidden, errors.New("current password is wrong"))
		return false
	}
	return true
}

func (h *Hosted) handlePassword(w http.ResponseWriter, r *http.Request, u *accounts.User) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return
	}
	if !h.checkPassword(w, r, u, req.Current) {
		return
	}
	if err := h.Accounts.SetPassword(u.ID, req.New); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	// SetPassword ended every session; keep this browser logged in
	if err := h.startSession(w, u); err != nil {
		writeErr(w, http.StatusInternalServerError, errors.New("password changed; please log in again"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Hosted) handleLogoutAll(w http.ResponseWriter, r *http.Request, u *accounts.User) {
	if err := h.Accounts.EndAllSessions(u.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, errors.New("couldn't log out"))
		return
	}
	h.setCookie(w, "", time.Unix(0, 0), -1)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (h *Hosted) handleDeleteAccount(w http.ResponseWriter, r *http.Request, u *accounts.User) {
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad request"))
		return
	}
	if !h.checkPassword(w, r, u, req.Password) {
		return
	}
	if err := h.Accounts.DeleteUser(u.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, errors.New("couldn't delete the account"))
		return
	}
	if err := h.Pool.Remove(u.TenantID); err != nil {
		writeErr(w, http.StatusInternalServerError, errors.New("account deleted, but removing its stored memory failed; contact the admin"))
		return
	}
	h.setCookie(w, "", time.Unix(0, 0), -1)
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// ---- admin --------------------------------------------------------

func pathID(r *http.Request) (int64, error) {
	return strconv.ParseInt(r.PathValue("id"), 10, 64)
}

func (h *Hosted) handleAdminWaitlist(w http.ResponseWriter, r *http.Request, _ *accounts.User) {
	wl, err := h.Accounts.Waitlist()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if wl == nil {
		wl = []accounts.WaitlistEntry{}
	}
	writeJSON(w, http.StatusOK, wl)
}

func (h *Hosted) handleAdminApprove(w http.ResponseWriter, r *http.Request, _ *accounts.User) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad id"))
		return
	}
	email, token, err := h.Accounts.Approve(id, h.LinkTTL)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"email": email, "link": h.link(token)})
}

func (h *Hosted) handleAdminDecline(w http.ResponseWriter, r *http.Request, _ *accounts.User) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad id"))
		return
	}
	if err := h.Accounts.Decline(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type adminUser struct {
	accounts.User
	UsageBytes int64 `json:"usage_bytes"`
}

func (h *Hosted) handleAdminUsers(w http.ResponseWriter, r *http.Request, _ *accounts.User) {
	users, err := h.Accounts.Users()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	out := make([]adminUser, 0, len(users))
	for _, u := range users {
		used, _ := h.Pool.Usage(u.TenantID)
		out = append(out, adminUser{User: u, UsageBytes: used})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Hosted) handleAdminResetLink(w http.ResponseWriter, r *http.Request, _ *accounts.User) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad id"))
		return
	}
	u, err := h.Accounts.UserByID(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err)
		return
	}
	token, err := h.Accounts.NewLink("reset", u.Email, h.LinkTTL)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"email": u.Email, "link": h.link(token)})
}

// ---- API tokens (managed from a browser session only) -------------

func (h *Hosted) handleTokens(w http.ResponseWriter, r *http.Request, u *accounts.User) {
	toks, err := h.Accounts.Tokens(u.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, toks)
}

func (h *Hosted) handleNewToken(w http.ResponseWriter, r *http.Request, u *accounts.User) {
	var req struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, errors.New(`want {"name": ..., "scope": "capture"|"full"}`))
		return
	}
	token, t, err := h.Accounts.NewToken(u.ID, req.Name, req.Scope)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "info": t, "base_url": h.BaseURL})
}

func (h *Hosted) handleRevokeToken(w http.ResponseWriter, r *http.Request, u *accounts.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = h.Accounts.RevokeToken(u.ID, id)
	}
	if err != nil {
		writeErr(w, http.StatusNotFound, errors.New("no such token"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}
