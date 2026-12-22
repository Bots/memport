package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/redact"
	"github.com/Bots/memport/internal/vectorstore"
	"github.com/Bots/memport/internal/wiki"
)

// Remote sends hook captures and recalls to a memport-web server
// (hosted mode) with an API token, instead of a local memory root.
type Remote struct {
	base  string
	token string
	http  *http.Client
	spool string // queued captures, see spool.go ("" = no queue)
	// wiki is this machine's wiki (MEMPORT_WIKI_PATH), searched next to
	// the server: notes stay on the machine that has them.
	wiki *wiki.Store
}

// SetWiki adds a local wiki folder to recall. A path that isn't an
// existing folder is ignored: nothing is created on this machine.
func (r *Remote) SetWiki(path string) {
	if path == "" {
		return
	}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		return
	}
	if w, err := wiki.Open(path, ""); err == nil {
		r.wiki = w
	}
}

func (r *Remote) localWiki(query string) []wiki.SearchResult {
	if r.wiki == nil {
		return nil
	}
	m, err := r.wiki.Search(query)
	if err != nil {
		return nil
	}
	return m
}

// LoadRemote checks the server URL and reads the token file. Plain
// http is only allowed to this machine: anywhere else the token and
// your turns would cross the network in the clear.
func LoadRemote(rawURL, tokenFile string) (*Remote, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(rawURL), "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("--remote %q: want a URL like https://memport.example.com", rawURL)
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return nil, fmt.Errorf("--remote %q: use https (plain http is only allowed to localhost)", rawURL)
	}
	if tokenFile == "" {
		return nil, errors.New("--remote needs --token-file (a file holding an API token from the Account page)")
	}
	b, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("token file: %w", err)
	}
	token := strings.TrimSpace(string(b))
	if !strings.HasPrefix(token, "mp_") || len(token) > 100 || strings.ContainsAny(token, " \n\t") {
		return nil, fmt.Errorf("%s doesn't hold a memport API token (they start with mp_)", tokenFile)
	}
	return &Remote{base: u.String(), token: token, http: &http.Client{Timeout: 8 * time.Second}, spool: DefaultSpoolDir(u.String())}, nil
}

// TokenFileTooOpen reports a token file others on this machine can read.
// Windows has no such permission bits (Go reports every file as 0666),
// so there it never warns.
func TokenFileTooOpen(path string) bool {
	if runtime.GOOS == "windows" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Mode().Perm()&0o077 != 0
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (r *Remote) post(path string, in, out any) error { return r.do("POST", path, in, out) }

// do sends one API request. in is sent as JSON when not nil; out, when
// not nil, receives the JSON reply.
func (r *Remote) do(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, r.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return &APIError{Status: resp.StatusCode, Msg: fmt.Sprintf("%s: %s (%d)", r.base, e.Error, resp.StatusCode)}
		}
		return &APIError{Status: resp.StatusCode, Msg: fmt.Sprintf("%s: HTTP %d", r.base, resp.StatusCode)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// APIError is a non-200 reply from the server.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return e.Msg }

// Recent lists the server's newest memories, those whose source starts
// with sourcePrefix when it isn't empty. The server returns at most 500.
func (r *Remote) Recent(limit int, sourcePrefix string) ([]vectorstore.Hit, error) {
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	if sourcePrefix != "" {
		q.Set("source", sourcePrefix)
	}
	var out []vectorstore.Hit
	err := r.do("GET", "/api/memories?"+q.Encode(), nil, &out)
	return out, err
}

// Remember stores text on the server as a deliberate memory (not a
// capture), scrubbing secrets here first.
func (r *Remote) Remember(text, source string) (memory.RememberResult, error) {
	scrubbed := redact.Text(strings.TrimSpace(text))
	var out memory.RememberResult
	err := r.post("/api/remember", map[string]string{"text": scrubbed.Text, "source": source}, &out)
	out.Redacted = append(scrubbed.Kinds, out.Redacted...)
	return out, err
}

// Recall searches the server's memory.
func (r *Remote) Recall(query string, topK int) (memory.RecallResult, error) {
	var out memory.RecallResult
	err := r.post("/api/recall", map[string]any{"q": query, "k": topK}, &out)
	if local := r.localWiki(query); len(local) > 0 {
		if len(local) > topK {
			local = local[:topK]
		}
		out.WikiMatches = local // the server keeps no wiki for this machine's notes
		if out.Query == "" {
			out.Query = query
		}
	}
	return out, err
}

// Forget deletes one memory by id; false when there's no such memory.
func (r *Remote) Forget(id int64) (bool, error) {
	err := r.do("DELETE", fmt.Sprintf("/api/memories/%d", id), nil, nil)
	var api *APIError
	if errors.As(err, &api) && api.Status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

// Import sends one batch of memories (at most memory.MaxImportBatch),
// keeping their source and date. The server skips text it has already.
func (r *Remote) Import(mems []memory.ExportMemory) (memory.ImportResult, error) {
	for i := range mems {
		mems[i].Text = redact.Text(mems[i].Text).Text
	}
	var out memory.ImportResult
	err := r.post("/api/import", map[string]any{"memories": mems}, &out)
	return out, err
}

// Prune runs memport's capture filters over the server's stored
// captures; see Prune.
func (r *Remote) Prune(dryRun bool) ([]Pruned, error) {
	var out struct {
		Pruned []Pruned `json:"pruned"`
	}
	err := r.post("/api/prune", map[string]bool{"dry_run": dryRun}, &out)
	return out.Pruned, err
}

// SetSpoolDir sets where captures queue while the server is down; ""
// turns the queue off.
func (r *Remote) SetSpoolDir(dir string) { r.spool = dir }

// SetTimeout changes the per-request timeout (8s by default, sized for
// hooks that must not hold up an agent).
func (r *Remote) SetTimeout(d time.Duration) { r.http.Timeout = d }

// Stats reports the server's counts for this account.
func (r *Remote) Stats() (memory.Stats, error) {
	var out memory.Stats
	err := r.do("GET", "/api/stats", nil, &out)
	return out, err
}

// Capture scrubs secrets here, before anything leaves the machine,
// then sends the text. The server applies pause, size and redaction
// rules again.
func (r *Remote) Capture(text, source string) (CaptureResult, error) {
	text = strings.TrimSpace(StripPastes(text))
	if len(text) < minCaptureChars {
		return CaptureResult{Skipped: "trivial"}, nil
	}
	if len(text) > MaxCaptureChars {
		text = keepEnds(text, MaxCaptureChars)
	}
	scrubbed := redact.Text(text)
	var out struct {
		Stored   bool     `json:"stored"`
		Skipped  string   `json:"skipped"`
		Redacted []string `json:"redacted"`
	}
	err := r.post("/api/hook/capture", map[string]string{"text": scrubbed.Text, "source": source}, &out)
	res := CaptureResult{Stored: out.Stored, Skipped: out.Skipped, Redacted: append(scrubbed.Kinds, out.Redacted...)}
	if err != nil {
		// server unreachable or failing: keep the turn for a later capture
		if retryable(err) && r.enqueue(scrubbed.Text, source) == nil {
			return CaptureResult{Skipped: "queued: " + err.Error(), Redacted: scrubbed.Kinds}, nil
		}
		return res, err
	}
	r.Flush()
	return res, nil
}

func (r *Remote) RecallContext(query string, topK int, minScore float32) (string, error) {
	return r.RecallContextSkipping(query, topK, minScore, "")
}

// RecallContextSkipping is RecallContext leaving out memories whose
// source starts with skipSource (see hooks.RecallContextSkipping). A
// server older than this ignores skip_source.
func (r *Remote) RecallContextSkipping(query string, topK int, minScore float32, skipSource string) (string, error) {
	query = strings.TrimSpace(query)
	if len(query) < 3 || IsAcknowledgement(query) {
		return "", nil
	}
	// the prompt leaves the machine like a capture does: scrubbed
	query = redact.Text(query).Text
	var out struct {
		Context string `json:"context"`
	}
	_, offset := time.Now().Zone()
	req := map[string]any{"prompt": query, "k": topK, "min_score": minScore, "utc_offset_minutes": offset / 60}
	if skipSource != "" {
		req["skip_source"] = skipSource
	}
	err := r.post("/api/hook/recall", req, &out)
	lines := wikiLines(r.localWiki(query))
	if len(lines) == 0 {
		return out.Context, err
	}
	if strings.TrimSpace(out.Context) == "" {
		return recallHeader + strings.Join(lines, "\n"), nil // the wiki still helps when the server can't
	}
	return strings.TrimRight(out.Context, "\n") + "\n" + strings.Join(lines, "\n"), err
}

// Check makes one harmless recall, to prove the URL and token work.
func (r *Remote) Check() error {
	_, err := r.RecallContext("memport connection check", 1, 0.99)
	return err
}
