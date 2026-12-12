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
	"strings"
	"time"

	"github.com/Bots/memport/internal/redact"
)

// Remote sends hook captures and recalls to a memport-web server
// (hosted mode) with an API token, instead of a local memory root.
type Remote struct {
	base  string
	token string
	http  *http.Client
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
	return &Remote{base: u.String(), token: token, http: &http.Client{Timeout: 8 * time.Second}}, nil
}

// TokenFileTooOpen reports a token file others on this machine can read.
func TokenFileTooOpen(path string) bool {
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

func (r *Remote) post(path string, in, out any) error {
	body, _ := json.Marshal(in)
	req, err := http.NewRequest("POST", r.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return fmt.Errorf("%s: %s (%d)", r.base, e.Error, resp.StatusCode)
		}
		return fmt.Errorf("%s: HTTP %d", r.base, resp.StatusCode)
	}
	return json.Unmarshal(data, out)
}

// Capture scrubs secrets here, before anything leaves the machine,
// then sends the text. The server applies pause, size and redaction
// rules again.
func (r *Remote) Capture(text, entity, source string) (CaptureResult, error) {
	text = strings.TrimSpace(text)
	if len(text) < minCaptureChars {
		return CaptureResult{Skipped: "trivial"}, nil
	}
	if len(text) > MaxCaptureChars {
		text = truncate(text, MaxCaptureChars)
	}
	scrubbed := redact.Text(text)
	var out struct {
		Stored   bool     `json:"stored"`
		Skipped  string   `json:"skipped"`
		Redacted []string `json:"redacted"`
	}
	err := r.post("/api/hook/capture", map[string]string{"text": scrubbed.Text, "entity": entity, "source": source}, &out)
	return CaptureResult{Stored: out.Stored, Skipped: out.Skipped, Redacted: append(scrubbed.Kinds, out.Redacted...)}, err
}

func (r *Remote) RecallContext(query string, topK int, minScore float32) (string, error) {
	query = strings.TrimSpace(query)
	if len(query) < 3 {
		return "", nil
	}
	var out struct {
		Context string `json:"context"`
	}
	err := r.post("/api/hook/recall", map[string]any{"prompt": query, "k": topK, "min_score": minScore}, &out)
	return out.Context, err
}

// Check makes one harmless recall, to prove the URL and token work.
func (r *Remote) Check() error {
	_, err := r.RecallContext("memport connection check", 1, 0.99)
	return err
}
