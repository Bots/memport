package webapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func (e *hostedEnv) bearer(token, cookie, method, path, body string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, req)
	return w
}

func (e *hostedEnv) newToken(cookie, name, scope string) (string, int64) {
	e.t.Helper()
	w := e.do(cookie, "POST", "/api/account/tokens", `{"name":"`+name+`","scope":"`+scope+`"}`)
	if w.Code != 200 {
		e.t.Fatalf("new token: %d %s", w.Code, w.Body)
	}
	var out struct {
		Token string
		Info  struct{ ID int64 }
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	if !strings.HasPrefix(out.Token, "mp_") {
		e.t.Fatalf("token %q", out.Token)
	}
	return out.Token, out.Info.ID
}

const longTurn = `{"user":"how do we deploy the api?","assistant":"BRAVO: the api deploys with caddy in front of a docker compose stack on the hetzner box"}`

func TestHostedTokens(t *testing.T) {
	e := newHostedEnv(t, 0)
	e.fillA()
	full, _ := e.newToken(e.cb, "laptop", "full")
	capture, capID := e.newToken(e.cb, "hooks", "capture")

	// a capture token stores into, and recalls from, its own account only
	w := e.bearer(capture, "", "POST", "/api/hook/capture", longTurn)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"stored":true`) {
		t.Fatalf("capture: %d %s", w.Code, w.Body)
	}
	w = e.bearer(capture, "", "POST", "/api/hook/recall", `{"prompt":"how does the api deploy with caddy"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "BRAVO") {
		t.Fatalf("recall own: %d %s", w.Code, w.Body)
	}
	w = e.bearer(capture, "", "POST", "/api/hook/recall", `{"prompt":"staging cluster nodes helsinki deploy keys ALPHAville"}`)
	if strings.Contains(w.Body.String(), "ALPHA") {
		t.Fatalf("bob's token recalled alice's memory: %s", w.Body)
	}
	if got := e.do(e.ca, "GET", "/api/memories", ""); strings.Contains(got.Body.String(), "BRAVO") {
		t.Fatal("bob's capture landed in alice's memory")
	}

	// capture scope: nothing but the two hook routes
	for _, r := range []struct{ m, p, b string }{
		{"GET", "/api/memories", ""}, {"GET", "/api/export", ""}, {"GET", "/api/recall?q=deploy", ""},
		{"GET", "/api/facts", ""}, {"DELETE", "/api/memories?source=remote-hook", ""},
		{"POST", "/api/capture", `{"paused":true}`}, {"POST", "/api/remember", `{"text":"x"}`},
		{"POST", "/api/reembed", `{}`},
	} {
		if w := e.bearer(capture, "", r.m, r.p, r.b); w.Code != http.StatusForbidden {
			t.Errorf("capture token %s %s: %d, want 403", r.m, r.p, w.Code)
		}
	}

	// a full token reaches bob's memory endpoints, not alice's data
	w = e.bearer(full, "", "GET", "/api/memories", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "BRAVO") || strings.Contains(w.Body.String(), "ALPHA") {
		t.Fatalf("full export: %d bravo=%v alpha=%v", w.Code, strings.Contains(w.Body.String(), "BRAVO"), strings.Contains(w.Body.String(), "ALPHA"))
	}

	// no token reaches account or admin endpoints, even with a session cookie alongside
	for _, p := range []string{"/api/account", "/api/account/tokens", "/api/admin/users", "/api/admin/waitlist"} {
		if w := e.bearer(full, e.admin, "GET", p, ""); w.Code == 200 {
			t.Errorf("token reached %s: %d", p, w.Code)
		}
	}
	if w := e.bearer(full, "", "POST", "/api/account/tokens", `{"name":"x","scope":"full"}`); w.Code == 200 {
		t.Error("a token minted another token")
	}
	// a token header makes the server ignore the cookie: alice's cookie + bob's token is bob
	if w := e.bearer(full, e.ca, "GET", "/api/memories", ""); w.Code != 200 || strings.Contains(w.Body.String(), "ALPHA") {
		t.Error("cookie overrode the token")
	}

	// alice can't list or revoke bob's tokens
	if w := e.do(e.ca, "GET", "/api/account/tokens", ""); strings.Contains(w.Body.String(), "hooks") {
		t.Error("alice sees bob's tokens")
	}
	if w := e.do(e.ca, "DELETE", "/api/account/tokens/"+itoa(capID), ""); w.Code != 404 {
		t.Errorf("alice revoking bob's token: %d", w.Code)
	}
	// list shows names and scopes, never the token
	w = e.do(e.cb, "GET", "/api/account/tokens", "")
	if !strings.Contains(w.Body.String(), `"hooks"`) || strings.Contains(w.Body.String(), capture) || strings.Contains(w.Body.String(), "mp_") {
		t.Errorf("token list: %s", w.Body)
	}

	// revoked and bogus tokens stop working
	if w := e.do(e.cb, "DELETE", "/api/account/tokens/"+itoa(capID), ""); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if w := e.bearer(capture, "", "POST", "/api/hook/recall", `{"prompt":"deploy"}`); w.Code != 401 {
		t.Errorf("revoked token: %d", w.Code)
	}
	for _, bad := range []string{"mp_nope", "", "Basic abc"} {
		req := httptest.NewRequest("GET", "/api/memories", nil)
		req.Header.Set("Authorization", map[bool]string{true: bad, false: "Bearer " + bad}[strings.HasPrefix(bad, "Basic")])
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, req)
		if w.Code != 401 && w.Code != 429 {
			t.Errorf("bad auth %q: %d", bad, w.Code)
		}
	}
	// deleting the account removes its tokens
	if w := e.do(e.cb, "POST", "/api/account/delete", `{"password":"`+testPW+`"}`); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if w := e.bearer(full, "", "GET", "/api/memories", ""); w.Code != 401 {
		t.Errorf("token after account delete: %d", w.Code)
	}
}

func TestHostedBadTokensAreRateLimited(t *testing.T) {
	e := newHostedEnv(t, 0)
	var last int
	for i := 0; i < 25; i++ {
		last = e.bearer("mp_guess", "", "GET", "/api/memories", "").Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("after 25 bad tokens: %d", last)
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestRecallByPostKeepsQueryOutOfURL(t *testing.T) {
	e := newHostedEnv(t, 0)
	e.fillA()
	w := e.do(e.ca, "POST", "/api/recall", `{"q":"what is my favorite city","k":3}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "ALPHAville") {
		t.Fatalf("POST recall: %d %s", w.Code, w.Body)
	}
	if w := e.do(e.ca, "GET", "/api/recall?q=favorite+city", ""); w.Code != 200 {
		t.Fatalf("GET recall: %d", w.Code)
	}
	if w := e.do(e.cb, "POST", "/api/recall", `{"q":"what is my favorite city"}`); strings.Contains(w.Body.String(), "ALPHAville") {
		t.Fatal("bob recalled alice's memory")
	}
}

func TestReembedEndpoint(t *testing.T) {
	e := newHostedEnv(t, 0)
	e.fillA()
	w := e.do(e.ca, "POST", "/api/reembed", `{}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"stale_model_chunks":0`) {
		t.Fatalf("reembed: %d %s", w.Code, w.Body)
	}
	if w := e.do("", "POST", "/api/reembed", `{}`); w.Code != 401 {
		t.Fatalf("anonymous reembed: %d", w.Code)
	}
}
