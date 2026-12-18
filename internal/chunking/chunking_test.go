package chunking

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestShortTextIsOneChunk(t *testing.T) {
	if got := ChunkText("  hello there  ", 800, 100); len(got) != 1 || got[0] != "hello there" {
		t.Fatalf("got %q", got)
	}
	if got := ChunkText("   ", 800, 100); got != nil {
		t.Fatalf("got %q", got)
	}
}

// One long paragraph, like an assistant reply with no blank lines: every
// piece must start and end on a word, never split a character, and stay
// within bounds.
func TestCutsFallBetweenWords(t *testing.T) {
	var b strings.Builder
	words := []string{"deploy", "the", "build", "server", "naïve", "café", "token", "capture", "résumé", "port"}
	for i := 0; i < 600; i++ {
		b.WriteString(words[i%len(words)])
		if i%17 == 16 {
			b.WriteString(". ")
		} else {
			b.WriteString(" ")
		}
	}
	text := b.String()
	chunks := ChunkText(text, 800, 100)
	if len(chunks) < 3 {
		t.Fatalf("want several chunks, got %d", len(chunks))
	}
	known := map[string]bool{}
	for _, w := range words {
		known[w] = true
	}
	for i, c := range chunks {
		if !utf8.ValidString(c) {
			t.Fatalf("chunk %d splits a character", i)
		}
		if len(c) > 800 {
			t.Errorf("chunk %d is %d bytes", i, len(c))
		}
		f := strings.Fields(c)
		first, last := strings.Trim(f[0], "."), strings.Trim(f[len(f)-1], ".")
		if !known[first] || !known[last] {
			t.Errorf("chunk %d cut mid-word: starts %q, ends %q", i, first, last)
		}
	}
}

func TestPrefersSentenceEnds(t *testing.T) {
	s := strings.Repeat("This sentence is about the staging server. ", 40)
	for i, c := range ChunkText(s, 800, 100) {
		if !strings.HasPrefix(c, "This sentence") {
			t.Errorf("chunk %d starts mid-sentence: %q", i, c[:30])
		}
		if !strings.HasSuffix(c, "server.") {
			t.Errorf("chunk %d ends mid-sentence: %q", i, c[len(c)-30:])
		}
	}
}

func TestParagraphsStillPack(t *testing.T) {
	p := strings.Repeat("word ", 50) // 250 bytes
	text := strings.Join([]string{p, p, p, p, p}, "\n\n")
	chunks := ChunkText(text, 800, 100)
	if len(chunks) != 2 {
		t.Fatalf("want 2 chunks, got %d", len(chunks))
	}
}

func TestOneHugeWord(t *testing.T) {
	s := strings.Repeat("é", 1000) // 2000 bytes, no spaces
	for i, c := range ChunkText(s, 800, 100) {
		if !utf8.ValidString(c) || len(c) > 800 {
			t.Fatalf("chunk %d: valid=%v len=%d", i, utf8.ValidString(c), len(c))
		}
	}
}
