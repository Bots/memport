package vectorstore

import (
	"math"
	"strings"
	"unicode"
)

// Keyword scoring (BM25) over chunk text, computed at search time from
// the rows already loaded for the cosine pass. It finds what embeddings
// are weak at (error codes, ticket ids, names, rare words) and gives the
// hash fallback real word weighting: "clickhouse" counts, "the" doesn't.

var stopWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a an and are as at be been but by can could did do does doing for from had has
		have how i if in into is it its just me my of on or our should so than that the their them then there these
		they this to too us was we were what when where which who whom why will with would you your yours about any
		all also get got still now ok yes no not use used using`) {
		m[w] = true
	}
	return m
}()

// keywords splits text into lowercase stemmed words, without stop words.
// Letters and digits stay together, so "E1047" and "INC-4471" (inc, 4471)
// survive as tokens.
func keywords(text string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if stopWords[f] {
			continue
		}
		out = append(out, stem(f))
	}
	return out
}

// stem trims common English endings so "deploys", "deploying" and
// "deployed" all match "deploy". Crude on purpose: it only has to map a
// question's word and a memory's word to the same key.
func stem(w string) string {
	if len(w) <= 3 {
		return w
	}
	for _, suf := range []string{"ing", "ies", "ed", "es", "ly", "s"} {
		if strings.HasSuffix(w, suf) && len(w)-len(suf) >= 3 {
			w = strings.TrimSuffix(w, suf)
			if suf == "ies" {
				w += "y"
			}
			break
		}
	}
	return w
}

// bm25 scores each document against the query (0 when they share no
// keyword), and says what share of the query's keyword weight each one
// covers: 0 to 1, rare words weighing more than common ones.
func bm25(query string, docs []string) (scores, coverage []float64) {
	const k1, b = 1.2, 0.75
	q := keywords(query)
	scores = make([]float64, len(docs))
	coverage = make([]float64, len(docs))
	if len(q) == 0 || len(docs) == 0 {
		return scores, coverage
	}
	toks := make([][]string, len(docs))
	df := map[string]int{}
	total := 0
	for i, d := range docs {
		toks[i] = keywords(d)
		total += len(toks[i])
		seen := map[string]bool{}
		for _, t := range toks[i] {
			if !seen[t] {
				seen[t] = true
				df[t]++
			}
		}
	}
	avg := float64(total) / float64(len(docs))
	if avg == 0 {
		avg = 1
	}
	n := float64(len(docs))
	uq := map[string]bool{}
	for _, t := range q {
		uq[t] = true
	}
	idf := func(t string) float64 { return math.Log(1 + (n-float64(df[t])+0.5)/(float64(df[t])+0.5)) }
	totalIDF := 0.0
	for t := range uq {
		totalIDF += idf(t)
	}
	for i := range docs {
		tf := map[string]int{}
		for _, t := range toks[i] {
			if uq[t] {
				tf[t]++
			}
		}
		dl := float64(len(toks[i]))
		for t := range uq {
			f := float64(tf[t])
			if f == 0 {
				continue
			}
			w := idf(t)
			scores[i] += w * f * (k1 + 1) / (f + k1*(1-b+b*dl/avg))
			coverage[i] += w / totalIDF
		}
	}
	return scores, coverage
}

// coverage is bm25's second result alone, for searches ranked by
// embeddings. Splitting every memory into words took longer than the
// rest of the search, so only memories that contain a query word's
// letters somewhere are split; the others can't cover anything.
func coverage(query string, docs []string) []float64 {
	out := make([]float64, len(docs))
	uq := map[string]bool{}
	for _, t := range keywords(query) {
		uq[t] = true
	}
	if len(uq) == 0 {
		return out
	}
	df := map[string]int{}
	has := make([][]string, len(docs))
	for i, d := range docs {
		low := strings.ToLower(d)
		maybe := false
		for t := range uq {
			// stem turns "queries" into "query", which it doesn't contain
			if strings.Contains(low, strings.TrimSuffix(t, "y")) {
				maybe = true
				break
			}
		}
		if !maybe {
			continue
		}
		seen := map[string]bool{}
		for _, t := range keywords(d) {
			if uq[t] && !seen[t] {
				seen[t] = true
				df[t]++
				has[i] = append(has[i], t)
			}
		}
	}
	n := float64(len(docs))
	idf := func(t string) float64 { return math.Log(1 + (n-float64(df[t])+0.5)/(float64(df[t])+0.5)) }
	total := 0.0
	for t := range uq {
		total += idf(t)
	}
	for i, ts := range has {
		for _, t := range ts {
			out[i] += idf(t) / total
		}
	}
	return out
}
