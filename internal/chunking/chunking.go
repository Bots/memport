// Package chunking splits long text into overlapping windows for
// the vector store. Simple paragraph-aware splitter -- good enough
// for memory-sized text (notes, conversation turns, short articles),
// not a general-purpose document pipeline.
package chunking

import "strings"

func ChunkText(text string, maxChars, overlap int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if len(text) <= maxChars {
		return []string{text}
	}

	var paragraphs []string
	for _, p := range strings.Split(text, "\n\n") {
		if p = strings.TrimSpace(p); p != "" {
			paragraphs = append(paragraphs, p)
		}
	}

	var chunks []string
	current := ""
	for _, para := range paragraphs {
		if current != "" && len(current)+len(para)+2 > maxChars {
			chunks = append(chunks, current)
			if overlap > 0 && len(current) >= overlap {
				current = current[len(current)-overlap:] + "\n\n" + para
			} else {
				current = para
			}
		} else if current != "" {
			current = current + "\n\n" + para
		} else {
			current = para
		}
	}
	if current != "" {
		chunks = append(chunks, current)
	}

	// A single paragraph longer than maxChars*1.5 still needs hard splitting.
	var final []string
	for _, c := range chunks {
		if len(c) <= int(float64(maxChars)*1.5) {
			final = append(final, c)
			continue
		}
		start := 0
		for start < len(c) {
			end := start + maxChars
			if end > len(c) {
				end = len(c)
			}
			final = append(final, c[start:end])
			if overlap > 0 && end-overlap > start {
				start = end - overlap
			} else {
				start = end
			}
		}
	}
	return final
}
