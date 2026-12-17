package embeddings

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestOllamaHostURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"0.0.0.0":                "http://127.0.0.1:11434",
		"0.0.0.0:11434":          "http://127.0.0.1:11434",
		"gpu-box":                "http://gpu-box:11434",
		"gpu-box:9000":           "http://gpu-box:9000",
		"http://gpu-box:9000/":   "http://gpu-box:9000",
		"https://ollama.example": "https://ollama.example:11434",
		"[::1]:11434":            "http://[::1]:11434",
	} {
		if got := ollamaHostURL(in); got != want {
			t.Errorf("ollamaHostURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOllamaURLFromEnvPrefersMemportSetting(t *testing.T) {
	t.Setenv("OLLAMA_HOST", "gpu-box")
	t.Setenv("MEMPORT_OLLAMA_URL", "http://other:1234")
	if got := OllamaURLFromEnv(); got != "http://other:1234" {
		t.Fatalf("got %q", got)
	}
	t.Setenv("MEMPORT_OLLAMA_URL", "")
	if got := OllamaURLFromEnv(); got != "http://gpu-box:11434" {
		t.Fatalf("got %q", got)
	}
}

// Big embeds go to Ollama a few texts at a time, in order: a slow
// server must never get a request too big to answer in time.
func TestOllamaEmbedSendsSmallBatchesInOrder(t *testing.T) {
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ollamaEmbedRequest
		json.NewDecoder(r.Body).Decode(&req)
		sizes = append(sizes, len(req.Input))
		var out ollamaEmbedResponse
		for _, in := range req.Input {
			n, _ := strconv.Atoi(strings.TrimPrefix(in, "t"))
			out.Embeddings = append(out.Embeddings, []float32{float32(n), 1})
		}
		json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()
	e, err := NewOllamaEmbedder(srv.URL, "m")
	if err != nil {
		t.Fatal(err)
	}
	sizes = nil
	texts := make([]string, 20)
	for i := range texts {
		texts[i] = "t" + strconv.Itoa(i)
	}
	vecs, err := e.Embed(texts)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sizes) != "[8 8 4]" {
		t.Fatalf("batches %v, want [8 8 4]", sizes)
	}
	for i, v := range vecs {
		if v[0] != float32(i) {
			t.Fatalf("vector %d out of order: %v", i, v)
		}
	}
}
