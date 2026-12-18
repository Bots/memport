// Package chunking splits long text into overlapping windows for
// the vector store. Simple paragraph-aware splitter -- good enough
// for memory-sized text (notes, conversation turns, short articles),
// not a general-purpose document pipeline.
//
// Every cut falls between words, after a sentence when one is near,
// and never inside a UTF-8 character: a recalled piece used to start
// mid-word ("st new. The old build...") because long paragraphs were
// cut at a byte count and the overlap began at an arbitrary byte.
package chunking

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

func ChunkText(text string, maxChars, overlap int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if len(text) <= maxChars {
		return []string{text}
	}

	// Paragraphs longer than a chunk are split into sentence-sized
	// pieces first, so the packing below only ever joins whole pieces.
	var pieces []string
	for _, p := range strings.Split(text, "\n\n") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		for len(p) > maxChars {
			cut := cutPoint(p, maxChars)
			pieces = append(pieces, strings.TrimSpace(p[:cut]))
			p = strings.TrimSpace(p[cut:])
		}
		if p != "" {
			pieces = append(pieces, p)
		}
	}

	var chunks []string
	current := ""
	for _, piece := range pieces {
		switch {
		case current == "":
			current = piece
		case len(current)+len(piece)+2 > maxChars:
			chunks = append(chunks, current)
			if tail := overlapTail(current, overlap); tail != "" && len(tail)+len(piece)+1 <= maxChars {
				current = tail + " " + piece
			} else {
				current = piece
			}
		default:
			current += "\n\n" + piece
		}
	}
	if current != "" {
		chunks = append(chunks, current)
	}
	return chunks
}

// cutPoint is where to end a piece of s no longer than max bytes: after
// the last sentence end in its second half, else at the last space,
// else (one enormous word) at a character boundary.
func cutPoint(s string, max int) int {
	window := s[:max]
	for i := len(window) - 1; i > max/2; i-- {
		if (window[i] == '.' || window[i] == '!' || window[i] == '?' || window[i] == '\n') &&
			i+1 < len(s) && (s[i+1] == ' ' || s[i+1] == '\n') {
			return i + 1
		}
	}
	if i := strings.LastIndexFunc(window, unicode.IsSpace); i > 0 {
		return i
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if cut == 0 {
		cut = max
	}
	return cut
}

// overlapTail is the end of s to repeat at the start of the next chunk,
// about n bytes, beginning at a sentence or at least a word.
func overlapTail(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return ""
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	tail := s[start:]
	for _, sep := range []string{". ", "! ", "? ", "\n"} {
		if i := strings.Index(tail, sep); i >= 0 && i+len(sep) < len(tail) {
			return strings.TrimSpace(tail[i+len(sep):])
		}
	}
	if i := strings.IndexFunc(tail, unicode.IsSpace); i >= 0 {
		return strings.TrimSpace(tail[i:])
	}
	return ""
}
