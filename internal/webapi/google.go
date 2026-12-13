package webapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Bots/memport/internal/accounts"
)

// Google is "Continue with Google" for hosted mode: OpenID Connect's
// authorization-code flow with PKCE, a one-time state bound to the
// browser by a cookie, and a nonce. It signs in existing accounts only.
type Google struct {
	ClientID     string
	ClientSecret string
	// endpoints; defaults are Google's (tests point them elsewhere)
	AuthURL  string
	TokenURL string
	HTTP     *http.Client

	mu      sync.Mutex
	pending map[string]googleFlow
}

type googleFlow struct {
	verifier, nonce, next string
	expires               time.Time
}

const (
	googleAuthURL   = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenURL  = "https://oauth2.googleapis.com/token"
	oauthCookie     = "memport_oauth"
	oauthFlowTTL    = 10 * time.Minute
	googleStartsPer = 30 // per IP per 15 minutes
)

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (g *Google) redirectURI(h *Hosted) string { return h.BaseURL + "/auth/google/callback" }

// handleGoogleStart sends the browser to Google.
func (h *Hosted) handleGoogleStart(w http.ResponseWriter, r *http.Request) {
	g := h.Google
	if h.lim.over("google-ip:"+clientIP(r, h.TrustProxy), googleStartsPer, failureWindow) {
		http.Redirect(w, r, "/login?error=locked", http.StatusSeeOther)
		return
	}
	h.lim.add("google-ip:" + clientIP(r, h.TrustProxy))
	state, verifier, nonce := randomString(24), randomString(48), randomString(24)
	challenge := sha256.Sum256([]byte(verifier))

	g.mu.Lock()
	if g.pending == nil {
		g.pending = map[string]googleFlow{}
	}
	now := h.now()
	for k, f := range g.pending { // drop abandoned flows
		if now.After(f.expires) {
			delete(g.pending, k)
		}
	}
	if len(g.pending) > 10_000 {
		g.mu.Unlock()
		http.Redirect(w, r, "/login?error=locked", http.StatusSeeOther)
		return
	}
	g.pending[state] = googleFlow{verifier: verifier, nonce: nonce, next: safeNext(r.URL.Query().Get("next")), expires: now.Add(oauthFlowTTL)}
	g.mu.Unlock()

	http.SetCookie(w, &http.Cookie{
		Name: oauthCookie, Value: state, Path: "/auth/google", MaxAge: int(oauthFlowTTL.Seconds()),
		HttpOnly: true, Secure: h.SecureCookies, SameSite: http.SameSiteLaxMode,
	})
	authURL := g.AuthURL
	if authURL == "" {
		authURL = googleAuthURL
	}
	q := url.Values{
		"client_id":             {g.ClientID},
		"redirect_uri":          {g.redirectURI(h)},
		"response_type":         {"code"},
		"scope":                 {"openid email"},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		"prompt":                {"select_account"},
	}
	http.Redirect(w, r, authURL+"?"+q.Encode(), http.StatusFound)
}

// handleGoogleCallback finishes the flow and starts a memport session.
func (h *Hosted) handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	g := h.Google
	fail := func(code string) {
		http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: "", Path: "/auth/google", MaxAge: -1, HttpOnly: true, Secure: h.SecureCookies, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, "/login?"+url.Values{"error": {code}}.Encode(), http.StatusSeeOther)
	}
	q := r.URL.Query()
	state := q.Get("state")
	c, err := r.Cookie(oauthCookie)
	if state == "" || err != nil || c.Value != state {
		fail("google_failed") // not started in this browser, or replayed
		return
	}
	g.mu.Lock()
	flow, ok := g.pending[state]
	delete(g.pending, state) // one use
	g.mu.Unlock()
	if !ok || h.now().After(flow.expires) {
		fail("google_failed")
		return
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		fail("google_cancelled")
		return
	}
	claims, err := g.exchange(h, q.Get("code"), flow.verifier)
	if err != nil || claims.Nonce != flow.nonce {
		fail("google_failed")
		return
	}
	u, err := h.Accounts.GoogleLogin(claims.Sub, claims.Email)
	switch {
	case errors.Is(err, accounts.ErrNoSuchUser):
		fail("google_noaccount")
		return
	case errors.Is(err, accounts.ErrGoogleMismatch):
		fail("google_mismatch")
		return
	case err != nil:
		fail("google_failed")
		return
	}
	if err := h.startSession(w, u); err != nil {
		fail("google_failed")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: "", Path: "/auth/google", MaxAge: -1, HttpOnly: true, Secure: h.SecureCookies, SameSite: http.SameSiteLaxMode})
	http.Redirect(w, r, flow.next, http.StatusSeeOther)
}

type idClaims struct {
	Iss           string `json:"iss"`
	Aud           string `json:"aud"`
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Nonce         string `json:"nonce"`
	Exp           int64  `json:"exp"`
}

// exchange trades the code for an ID token and checks its claims.
// The token comes straight from Google's token endpoint over TLS,
// authenticated with the client secret, so per OpenID Connect
// (Core 3.1.3.7) its signature needn't be checked again; issuer,
// audience, expiry, nonce and a verified email still are.
func (g *Google) exchange(h *Hosted, code, verifier string) (*idClaims, error) {
	tokenURL := g.TokenURL
	if tokenURL == "" {
		tokenURL = googleTokenURL
	}
	client := g.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.PostForm(tokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {g.ClientID},
		"client_secret": {g.ClientSecret},
		"redirect_uri":  {g.redirectURI(h)},
		"code_verifier": {verifier},
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("google token endpoint: %d", resp.StatusCode)
	}
	var tok struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.IDToken == "" {
		return nil, errors.New("google: no id_token")
	}
	parts := strings.Split(tok.IDToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("google: malformed id_token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	var c idClaims
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, err
	}
	switch {
	case c.Iss != "https://accounts.google.com" && c.Iss != "accounts.google.com":
		return nil, errors.New("google: wrong issuer")
	case c.Aud != g.ClientID:
		return nil, errors.New("google: wrong audience")
	case h.now().Unix() >= c.Exp:
		return nil, errors.New("google: expired token")
	case !c.EmailVerified || c.Email == "" || c.Sub == "":
		return nil, errors.New("google: no verified email")
	}
	return &c, nil
}
