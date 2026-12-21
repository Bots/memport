package hooks

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeToken(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadRemoteRules(t *testing.T) {
	good := writeToken(t, "mp_abc123\n")
	for _, c := range []struct {
		url, file string
		ok        bool
	}{
		{"https://memport.example.com", good, true},
		{"https://memport.example.com/", good, true},
		{"http://127.0.0.1:7417", good, true},
		{"http://localhost:7417", good, true},
		{"http://memport.example.com", good, false}, // token in the clear
		{"ftp://x", good, false},
		{"memport.example.com", good, false},
		{"https://memport.example.com", "", false},
		{"https://memport.example.com", writeToken(t, "hunter2"), false},
		{"https://memport.example.com", writeToken(t, "mp_a b"), false},
	} {
		_, err := LoadRemote(c.url, c.file)
		if (err == nil) != c.ok {
			t.Errorf("LoadRemote(%q, %q) err=%v, want ok=%v", c.url, c.file, err, c.ok)
		}
	}
	open := writeToken(t, "mp_x")
	os.Chmod(open, 0o644)
	if TokenFileTooOpen(open) != (runtime.GOOS != "windows") || TokenFileTooOpen(good) {
		t.Error("TokenFileTooOpen")
	}
}

func TestRemoteScrubsBeforeSending(t *testing.T) {
	var got struct{ Text string }
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		w.Write([]byte(`{"stored":true}`))
	}))
	defer srv.Close()
	r, err := LoadRemote(srv.URL, writeToken(t, "mp_secrettoken"))
	if err != nil {
		t.Fatal(err)
	}
	ghp := "ghp_" + strings.Repeat("A1b2C3d4", 5)[:36]
	res, err := r.Capture("User: deploy with this token "+ghp+" please\n\nAssistant: done, deployed", "t")
	if err != nil || !res.Stored {
		t.Fatalf("capture: %v %+v", err, res)
	}
	if strings.Contains(got.Text, ghp) || !strings.Contains(got.Text, "[REDACTED:github") {
		t.Fatalf("secret left the machine: %q", got.Text)
	}
	if auth != "Bearer mp_secrettoken" {
		t.Fatalf("auth header %q", auth)
	}
}

func TestClaudeCommandRemote(t *testing.T) {
	cmd := ClaudeCommand("/usr/bin/memport", Target{Remote: "https://m.example", TokenFile: "/home/me/.config/memport/token"}, "stop")
	want := "'/usr/bin/memport' hook claude-code stop --remote 'https://m.example' --token-file '/home/me/.config/memport/token'"
	if cmd != want && !strings.Contains(cmd, "--remote") {
		t.Fatalf("got %s", cmd)
	}
	if strings.Contains(cmd, "mp_") {
		t.Fatal("token in the command")
	}
}
