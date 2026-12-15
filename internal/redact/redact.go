// Package redact strips secrets out of text before memport stores it.
//
// With automatic capture (hooks store every turn, MCP agents save on
// their own) whatever a user pastes into a chat would otherwise land
// in vectors.db and maybe a server copy of it. memport is a memory,
// not a vault: it keeps the context around a secret and drops the
// secret itself.
//
// The rules lean towards catching too much over too little, but stay
// away from things that only look random: git SHAs, UUIDs and other
// lowercase hex are left alone.
package redact

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

// Result is the scrubbed text plus which kinds of secret were found.
type Result struct {
	Text  string
	Kinds []string // sorted, unique; empty if nothing was redacted
}

// Changed reports whether anything was redacted.
func (r Result) Changed() bool { return len(r.Kinds) > 0 }

type rule struct {
	kind string
	re   *regexp.Regexp
	// keep is the submatch index to keep verbatim in front of the
	// marker (e.g. "password: " stays, the value goes). 0 = replace
	// the whole match.
	keep int
}

// Order matters: specific formats first, so a key gets its real name
// rather than "generic-secret".
var rules = []rule{
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`), 0},
	{"anthropic-key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{20,}`), 0},
	{"openai-key", regexp.MustCompile(`\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_\-]{20,}`), 0},
	{"github-token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{50,})\b`), 0},
	{"gitlab-token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}`), 0},
	{"aws-access-key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), 0},
	{"slack-token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9-]{10,}`), 0},
	{"stripe-key", regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,}`), 0},
	{"google-api-key", regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}`), 0},
	{"npm-token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`), 0},
	{"huggingface-token", regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}\b`), 0},
	{"twilio-key", regexp.MustCompile(`\bSK[0-9a-f]{32}\b`), 0},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), 0},
	{"bearer-token", regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9\-._~+/]{16,}=*`), 1},
	{"url-credentials", regexp.MustCompile(`(\b[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s:/@]+:)[^\s@/]+@`), 1},
	// Server logins: a user@IPv4 login target (root@203.0.113.7), and
	// the user@host argument of an ssh/scp/sftp/mosh command. Not a
	// password, but host plus account is most of what an attacker
	// needs. E-mail addresses outside such a command are left alone.
	{"server-login", regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_.\-]*@(?:\d{1,3}\.){3}\d{1,3}\b`), 0},
	{"server-login", regexp.MustCompile(`(\b(?:ssh|scp|sftp|mosh)\s(?:[^\n@]*?\s)?)[A-Za-z_][A-Za-z0-9_.\-]*@[A-Za-z0-9][A-Za-z0-9.\-]*`), 1},
	// key = value / key: value / "key": "value" for secret-ish key names
	{"assigned-secret", regexp.MustCompile(
		`(?i)(\b[A-Za-z0-9_.\-]*(?:password|passwd|passphrase|secret|token|api[_\-]?key|apikey|access[_\-]?key|private[_\-]?key|client[_\-]?secret|auth[_\-]?token|session[_\-]?key)[A-Za-z0-9_.\-]*["']?\s*[:=]\s*)` +
			`("[^"\n]{4,}"|'[^'\n]{4,}'|[^\s"',;]{6,})`), 1},
	// plain-English "the api key is 3f1c2a9e-8b7d-..." / "deploy token Ab12...": a
	// key word, then a long value that is mostly digits or capitals (so
	// "secret santa-gift-exchange" stays). Catches keys that are UUIDs or
	// lowercase hex, which the entropy check leaves alone.
	{"stated-secret", regexp.MustCompile(`(?i)(\b(?:api[ _\-]?key|access[ _\-]?key|secret[ _\-]?key|auth[ _\-]?token|access[ _\-]?token|token|secret)\s+(?:is\s+|was\s+)?:?\s*)([A-Za-z0-9][A-Za-z0-9_\-]{19,})`), 1},
	// plain-English "my password is hunter22"
	{"stated-password", regexp.MustCompile(`(?i)(\b(?:password|passcode|passphrase|pin code)\s+(?:is|was)\s*:?\s+)\S{4,}`), 1},
}

var candidate = regexp.MustCompile(`[A-Za-z0-9+/_\-]{32,}={0,2}`)

// Text scrubs s.
func Text(s string) Result {
	found := map[string]bool{}
	for _, r := range rules {
		s = r.re.ReplaceAllStringFunc(s, func(m string) string {
			if strings.Contains(m, "[REDACTED") {
				return m // already handled by an earlier, more specific rule
			}
			if r.kind == "assigned-secret" && (looksLikePlaceholder(m) || notASecretValue(r.re.FindStringSubmatch(m))) {
				return m
			}
			if r.kind == "stated-secret" && (looksLikePlaceholder(m) || !mostlyDigitsOrCaps(r.re.FindStringSubmatch(m)[2])) {
				return m
			}
			found[r.kind] = true
			marker := "[REDACTED:" + r.kind + "]"
			if r.keep > 0 {
				sub := r.re.FindStringSubmatch(m)
				if len(sub) > r.keep {
					return sub[r.keep] + marker
				}
			}
			return marker
		})
	}
	s = candidate.ReplaceAllStringFunc(s, func(m string) string {
		if !highEntropy(m) {
			return m
		}
		found["high-entropy-string"] = true
		return "[REDACTED:high-entropy-string]"
	})
	kinds := make([]string, 0, len(found))
	for k := range found {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return Result{Text: s, Kinds: kinds}
}

var (
	numericValue = regexp.MustCompile(`^["']?-?[0-9][0-9_.,]*[a-zA-Z%]{0,2}["']?\.?$`)
	countKey     = regexp.MustCompile(`(?i)tokens["']?\s*[:=]\s*$`)
	passwordKey  = regexp.MustCompile(`(?i)pass(word|wd|phrase|code)|secret|(?:^|[^a-z])pin(?:[^a-z]|$)`)
)

// notASecretValue skips settings that only share a word with secrets:
// max_tokens: 4096, threshold_tokens: 120000, auth_token_enabled: true.
func notASecretValue(sub []string) bool {
	if len(sub) < 3 {
		return false
	}
	key, val := sub[1], strings.ToLower(strings.Trim(sub[2], `"'`))
	if passwordKey.MatchString(key) && !countKey.MatchString(key) {
		// a number under a password-ish name is a PIN or password, not a setting
		switch val {
		case "true", "false", "null", "none", "nil":
			return true
		}
		return false
	}
	switch val {
	case "true", "false", "null", "none", "nil", "yes", "no", "on", "off", "required", "optional":
		return true
	}
	return numericValue.MatchString(sub[2]) || countKey.MatchString(key)
}

// mostlyDigitsOrCaps: a quarter or more of v's letters and digits are
// digits or capitals, and it has at least three digits. Keys and IDs
// pass; hyphenated words ("santa-gift-exchange-2026-plan") don't.
func mostlyDigitsOrCaps(v string) bool {
	n, dc, d := 0, 0, 0
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9':
			n++
			dc++
			d++
		case r >= 'A' && r <= 'Z':
			n++
			dc++
		case r >= 'a' && r <= 'z':
			n++
		}
	}
	return n > 0 && d >= 3 && dc*4 >= n
}

// looksLikePlaceholder skips docs-style values such as
// password: <your password>, token=${TOKEN}, api_key: "xxxxxx".
func looksLikePlaceholder(m string) bool {
	low := strings.ToLower(m)
	for _, p := range []string{"<", "${", "{{", "xxxx", "****", "redacted", "example", "changeme", "your_", "your-", "placeholder", "process.env", "os.getenv", "os.environ"} {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

// highEntropy flags long mixed-case alphanumeric runs that look like
// generated keys. Lowercase-only hex (SHAs, UUID parts) never passes:
// it needs upper, lower and digits, and high Shannon entropy.
func highEntropy(s string) bool {
	// Names built from short words (MetalPlates017A_2K-JPG_Roughness,
	// Model-V4-Flash-Q4_K, /home/me/Videos/clip_v2) aren't keys: a
	// generated secret has a long unbroken random run.
	longest := 0
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' || r == '/' || r == '.' }) {
		if len(part) > longest {
			longest = len(part)
		}
	}
	if longest < 20 {
		return false
	}
	var upper, lower, digit bool
	for _, c := range s {
		switch {
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= '0' && c <= '9':
			digit = true
		}
	}
	if !(upper && lower && digit) {
		return false
	}
	counts := map[rune]int{}
	for _, c := range s {
		counts[c]++
	}
	var h float64
	n := float64(len(s))
	for _, c := range counts {
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h >= 4.2
}
