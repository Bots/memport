package embeddings

import "testing"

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
