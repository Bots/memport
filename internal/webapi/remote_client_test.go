package webapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/wiki"
)

// The remote client memport-mcp --remote uses, against a real hosted
// handler: save, recall, stats and forget all reach the token's account.
func TestRemoteClientMemoryCalls(t *testing.T) {
	e := newHostedEnv(t, 0)
	full, _ := e.newToken(e.cb, "laptop", "full")
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	tf := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tf, []byte(full+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := hooks.LoadRemote(srv.URL, tf)
	if err != nil {
		t.Fatal(err)
	}

	res, err := r.Remember("The build server has 64 GB of RAM and 16 cores.", "agent")
	if err != nil || !res.Stored {
		t.Fatalf("remember: %+v %v", res, err)
	}
	rec, err := r.Recall("how much RAM does the build server have", 5)
	if err != nil || len(rec.VectorHits) == 0 || !strings.Contains(rec.VectorHits[0].Text, "64 GB") {
		t.Fatalf("recall: %+v %v", rec, err)
	}
	if !strings.Contains(rec.AsText(), "64 GB") {
		t.Fatalf("recall text: %s", rec.AsText())
	}
	st, err := r.Stats()
	if err != nil || st.VectorChunks != 1 || st.Root != "" {
		t.Fatalf("stats: %+v %v", st, err)
	}
	ok, err := r.Forget(rec.VectorHits[0].ID)
	if err != nil || !ok {
		t.Fatalf("forget: %v %v", ok, err)
	}
	ok, err = r.Forget(rec.VectorHits[0].ID)
	if err != nil || ok {
		t.Fatalf("forget again: want false, nil; got %v %v", ok, err)
	}
}

// memport push: memories keep their source and date, a second push adds
// nothing, and secrets are scrubbed.
func TestRemoteImportKeepsSourceAndDate(t *testing.T) {
	e := newHostedEnv(t, 0)
	full, _ := e.newToken(e.cb, "laptop", "full")
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	tf := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tf, []byte(full), 0o600)
	r, err := hooks.LoadRemote(srv.URL, tf)
	if err != nil {
		t.Fatal(err)
	}
	when := float64(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC).Unix())
	mems := []memory.ExportMemory{
		{Text: "Staging runs on three nodes in Helsinki.", Source: "hermes:local-abc", Created: when},
		{Text: "The deploy key is ghp_" + strings.Repeat("a", 36), Source: "cli", Created: when},
		{Text: "  ", Source: "cli", Created: when},
	}
	res, err := r.Import(mems)
	if err != nil || res.Added != 2 || res.Skipped != 1 {
		t.Fatalf("first push: %+v %v", res, err)
	}
	res, err = r.Import(mems)
	if err != nil || res.Added != 0 || res.Skipped != 3 {
		t.Fatalf("second push: %+v %v", res, err)
	}
	rec, err := r.Recall("where does staging run", 5)
	if err != nil || len(rec.VectorHits) == 0 {
		t.Fatalf("recall: %v", err)
	}
	h := rec.VectorHits[0]
	if h.Source != "hermes:local-abc" || h.Created.Unix() != int64(when) {
		t.Fatalf("source/date not kept: %s %v", h.Source, h.Created)
	}
	all, _ := r.Recall("deploy key", 5)
	for _, h := range all.VectorHits {
		if strings.Contains(h.Text, "ghp_") {
			t.Fatalf("secret stored: %q", h.Text)
		}
	}
}

// Forgetting through an API token lands in the trash with the token's
// name, and the web session can restore it.
func TestForgetByTokenIsLoggedAndRestorable(t *testing.T) {
	e := newHostedEnv(t, 0)
	full, _ := e.newToken(e.cb, "laptop", "full")
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	tf := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tf, []byte(full), 0o600)
	r, _ := hooks.LoadRemote(srv.URL, tf)
	r.Remember("The office wifi network is Gantry-5G.", "web")
	rec, _ := r.Recall("office wifi", 1)
	id := rec.VectorHits[0].ID
	if ok, err := r.Forget(id); err != nil || !ok {
		t.Fatalf("forget: %v %v", ok, err)
	}
	w := e.do(e.cb, "GET", "/api/trash", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"deleted_by":"token \"laptop\""`) {
		t.Fatalf("trash: %d %s", w.Code, w.Body)
	}
	w = e.do(e.cb, "POST", fmt.Sprintf("/api/trash/%d/restore", id), "{}")
	if w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	if rec, _ := r.Recall("office wifi", 1); len(rec.VectorHits) == 0 || rec.VectorHits[0].ID != id {
		t.Fatalf("not restored: %+v", rec)
	}
	w = e.do(e.cb, "GET", "/api/forget-log", "")
	if !strings.Contains(w.Body.String(), `"action":"restored"`) || !strings.Contains(w.Body.String(), `"by":"web"`) {
		t.Fatalf("log: %s", w.Body)
	}
}

// A wiki on this machine is searched next to the server, and still
// answers when the server can't be reached.
func TestRemoteRecallIncludesLocalWiki(t *testing.T) {
	e := newHostedEnv(t, 0)
	full, _ := e.newToken(e.cb, "laptop", "full")
	srv := httptest.NewServer(e.h)
	tf := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tf, []byte(full), 0o600)
	r, _ := hooks.LoadRemote(srv.URL, tf)
	r.SetSpoolDir("")

	wikiDir := t.TempDir()
	w, err := wiki.Open(wikiDir, "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WritePage("Build server", "The build server has 64 GB of RAM and lives in rack 3.", "entities", []string{"confirmed"}, "test"); err != nil {
		t.Fatal(err)
	}
	r.SetWiki(wikiDir)
	r.Remember("Staging resets every Sunday night.", "web")

	ctx, err := r.RecallContext("which rack is the build server in", 5, 0.25)
	if err != nil || !strings.Contains(ctx, "wiki entities/build-server") {
		t.Fatalf("context: %q %v", ctx, err)
	}
	rec, _ := r.Recall("build server rack", 5)
	if len(rec.WikiMatches) == 0 || rec.WikiMatches[0].Slug != "build-server" {
		t.Fatalf("recall: %+v", rec.WikiMatches)
	}
	srv.Close()
	ctx, _ = r.RecallContext("which rack is the build server in", 5, 0.25)
	if !strings.Contains(ctx, "build-server") {
		t.Fatalf("offline: %q", ctx)
	}
	// a path that doesn't exist creates nothing
	missing := filepath.Join(t.TempDir(), "nope")
	r.SetWiki(missing)
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("SetWiki created a folder")
	}
}

func TestRemoteRecallSkipsOwnSession(t *testing.T) {
	e := newHostedEnv(t, 0)
	capture, _ := e.newToken(e.cb, "hooks", "capture")
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	tf := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tf, []byte(capture+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := hooks.LoadRemote(srv.URL, tf)
	if err != nil {
		t.Fatal(err)
	}
	r.SetSpoolDir(t.TempDir())
	for src, turn := range map[string]string{
		"hook:claude-code:old": hooks.Turn("what port does the staging dashboard use", "Port 8443, behind the VPN."),
		"hook:claude-code:now": hooks.Turn("staging dashboard port again", "Still port 8443 on the staging dashboard."),
	} {
		if res, err := r.Capture(turn, src); err != nil || !res.Stored {
			t.Fatalf("capture %s: %+v %v", src, res, err)
		}
	}
	out, err := r.RecallContextSkipping("staging dashboard port", 5, 0.25, "hook:claude-code:now")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Still port 8443") || !strings.Contains(out, "behind the VPN") {
		t.Errorf("server didn't skip the asking session:\n%s", out)
	}
	if out, _ := r.RecallContextSkipping("k done", 5, 0.25, ""); out != "" {
		t.Errorf("acknowledgement recalled: %q", out)
	}
}

func TestHookRecallDatesInCallersZone(t *testing.T) {
	e := newHostedEnv(t, 0)
	capture, _ := e.newToken(e.cb, "hooks", "capture")
	if w := e.bearer(capture, "", "POST", "/api/hook/capture", `{"text":"User: what port does the staging dashboard use\n\nAssistant: Port 8443, behind the VPN.","source":"hook:t"}`); w.Code != 200 {
		t.Fatalf("capture: %d %s", w.Code, w.Body)
	}
	date := func(offset int) string {
		body := fmt.Sprintf(`{"prompt":"staging dashboard port","utc_offset_minutes":%d}`, offset)
		w := e.bearer(capture, "", "POST", "/api/hook/recall", body)
		var out struct{ Context string }
		json.Unmarshal(w.Body.Bytes(), &out)
		i := strings.Index(out.Context, "- (")
		if i < 0 {
			t.Fatalf("no memory in %q", out.Context)
		}
		return out.Context[i+3 : i+13]
	}
	east, west := date(14*60), date(-12*60)
	want := time.Now().UTC().Add(14 * time.Hour).Format("2006-01-02")
	if east != want || east == west {
		t.Errorf("dates: +14h %s (want %s), -12h %s", east, want, west)
	}
}
