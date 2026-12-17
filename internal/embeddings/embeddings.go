// Package embeddings provides a pluggable Embedder interface with two
// backends: Ollama (real neural embeddings over local HTTP, no API
// key, but requires Ollama running) and a pure-Go hashed bag-of-words
// fallback (zero dependencies, always works, lower quality).
//
// AutoEmbedder tries Ollama once at startup and falls back silently
// if it's unreachable or the model isn't pulled, so memport never
// hard-fails on a missing embedding backend -- it just degrades.
package embeddings

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// Embedder turns text into fixed-size vectors. Implementations must
// be safe for concurrent use.
type Embedder interface {
	Embed(texts []string) ([][]float32, error)
	Dim() int
	Name() string
}

// ---- Ollama backend --------------------------------------------------

const defaultOllamaURL = "http://localhost:11434"

type OllamaEmbedder struct {
	baseURL string
	model   string
	dim     int
	client  *http.Client
}

type ollamaEmbedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type ollamaEmbedResponse struct {
	Embeddings [][]float32 `json:"embeddings"`
}

// NewOllamaEmbedder probes the given model and returns an error if
// Ollama isn't reachable or the model can't produce an embedding --
// callers should treat that as "fall back", not "fatal".
func NewOllamaEmbedder(baseURL, model string) (*OllamaEmbedder, error) {
	if baseURL == "" {
		baseURL = defaultOllamaURL
	}
	e := &OllamaEmbedder{
		baseURL: strings.TrimRight(baseURL, "/"),
		model:   model,
		client:  &http.Client{},
	}
	probe, err := e.Embed([]string{"dimension probe"})
	if err != nil {
		return nil, err
	}
	if len(probe) == 0 || len(probe[0]) == 0 {
		return nil, fmt.Errorf("ollama: empty embedding returned for model %q", model)
	}
	e.dim = len(probe[0])
	return e, nil
}

// ollamaBatch caps how many texts go in one request. On a small server
// with no GPU (2 vCPUs) 32 memories took longer than any sane timeout;
// 8 at a time keeps each request short and the time limit meaningful.
const ollamaBatch = 8

// ollamaTimeout is the time limit for one request of n texts: enough for
// a slow CPU, and still quick to give up on an Ollama that hangs.
func ollamaTimeout(n int) time.Duration { return 15*time.Second + time.Duration(n)*5*time.Second }

func (e *OllamaEmbedder) Embed(texts []string) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for i := 0; i < len(texts); i += ollamaBatch {
		vecs, err := e.embedBatch(texts[i:min(i+ollamaBatch, len(texts))])
		if err != nil {
			return nil, err
		}
		out = append(out, vecs...)
	}
	return out, nil
}

func (e *OllamaEmbedder) embedBatch(texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(ollamaEmbedRequest{Model: e.model, Input: texts})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), ollamaTimeout(len(texts)))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", e.baseURL+"/api/embed", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ollama: request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("ollama: status %d (is %q pulled? try: ollama pull %s)", resp.StatusCode, e.model, e.model)
	}
	var out ollamaEmbedResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("ollama: decode: %w", err)
	}
	if len(out.Embeddings) != len(texts) {
		return nil, fmt.Errorf("ollama: expected %d embeddings, got %d", len(texts), len(out.Embeddings))
	}
	return out.Embeddings, nil
}

func (e *OllamaEmbedder) Dim() int     { return e.dim }
func (e *OllamaEmbedder) Name() string { return "ollama:" + e.model }

// ---- Pure-Go hashed bag-of-words fallback -----------------------------

const hashDim = 512

// HashEmbedder needs no external process and no network. It hashes
// each token into one of hashDim buckets (the "hashing trick"),
// counts occurrences, and L2-normalizes. This is not remotely as
// good as a real neural embedding -- it catches shared vocabulary,
// not meaning -- but it means memport works out of the box with
// nothing installed, and upgrades automatically once Ollama is
// available. See the Documint RAG skill's note on the same pattern:
// a deterministic fallback so search never hard-breaks.
type HashEmbedder struct {
	// Why says why Ollama wasn't used, when AutoSelect fell back.
	Why string
}

func NewHashEmbedder() *HashEmbedder { return &HashEmbedder{} }

func (h *HashEmbedder) Embed(texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = hashVector(t)
	}
	return out, nil
}

func (h *HashEmbedder) Dim() int     { return hashDim }
func (h *HashEmbedder) Name() string { return "hash-bow-fallback" }

func hashVector(text string) []float32 {
	vec := make([]float32, hashDim)
	for _, tok := range tokenize(text) {
		hsh := fnv.New32a()
		hsh.Write([]byte(tok))
		idx := int(hsh.Sum32() % uint32(hashDim))
		vec[idx]++
	}
	var norm float64
	for _, v := range vec {
		norm += float64(v) * float64(v)
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		return vec
	}
	for i := range vec {
		vec[i] = float32(float64(vec[i]) / norm)
	}
	return vec
}

func tokenize(text string) []string {
	text = strings.ToLower(text)
	var tokens []string
	var cur strings.Builder
	for _, r := range text {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// ---- Auto-selection ----------------------------------------------------

const DefaultOllamaModel = "nomic-embed-text"

// OllamaURLFromEnv is the Ollama address from the environment:
// MEMPORT_OLLAMA_URL, else Ollama's own OLLAMA_HOST (which may be a bare
// "host", "host:port" or "0.0.0.0", a bind address meaning this
// machine), else "" for the default http://localhost:11434.
func OllamaURLFromEnv() string {
	if u := strings.TrimSpace(os.Getenv("MEMPORT_OLLAMA_URL")); u != "" {
		return u
	}
	return ollamaHostURL(os.Getenv("OLLAMA_HOST"))
}

func ollamaHostURL(h string) string {
	h = strings.TrimSpace(h)
	if h == "" {
		return ""
	}
	scheme := "http://"
	if i := strings.Index(h, "://"); i >= 0 {
		scheme, h = h[:i+3], h[i+3:]
	}
	h = strings.TrimRight(h, "/")
	host, port, err := net.SplitHostPort(h)
	if err != nil {
		host, port = strings.Trim(h, "[]"), "11434"
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return scheme + net.JoinHostPort(host, port)
}

// ModelFromEnv is the embedding model named by MEMPORT_EMBED_MODEL, or
// "" for DefaultOllamaModel.
func ModelFromEnv() string { return strings.TrimSpace(os.Getenv("MEMPORT_EMBED_MODEL")) }

// AutoSelect tries Ollama first (real embeddings, no API key, just a
// local HTTP call), falling back to the zero-dependency hash
// embedder if Ollama isn't running or the model isn't pulled. It
// never returns an error -- there's always at least the fallback.
func AutoSelect(ollamaURL, ollamaModel string) Embedder {
	if ollamaModel == "" {
		ollamaModel = DefaultOllamaModel
	}
	e, err := NewOllamaEmbedder(ollamaURL, ollamaModel)
	if err == nil {
		return e
	}
	return &HashEmbedder{Why: err.Error()}
}
