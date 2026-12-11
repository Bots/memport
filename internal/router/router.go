// Package router decides where a new memory goes, and where a query
// should look, across the three tiers. The default implementation
// needs no API key and no LLM call: regex catches the common "my X
// is Y" / "X's Y is Z" fact pattern for the structured tier,
// length/shape decides whether something is worth flagging for the
// wiki tier, and the vector tier is the universal fallback.
package router

import (
	"regexp"
	"strings"
)

// DefaultWikiLengthThreshold is the fallback used when a Router is
// constructed with threshold <= 0 (via New(0)). It's a guess, not a
// measurement -- callers who want something more principled should
// pass an explicit value to New instead of trusting this number.
const DefaultWikiLengthThreshold = 280

type ExtractedFact struct {
	Entity string
	Key    string
	Value  string
}

type WriteDecision struct {
	StoreInVector bool
	Facts         []ExtractedFact
	SuggestWiki   bool
	WikiTitleHint string
}

type ReadPlan struct {
	CheckStructured bool
	StructuredHint  [2]string // (entity, key); zero value means "no hint"
	CheckVector     bool
	CheckWiki       bool
}

type factPattern struct {
	re          *regexp.Regexp
	fixedEntity string // "" means group 1 is the entity
	fixedKey    string // "" means the next group is the key; set means the sole remaining group is the value
}

var factPatterns = []factPattern{
	// "my favorite color is blue" / "remember my birthday is june 3rd"
	{regexp.MustCompile(`(?i)^(?:remember(?:\s+that)?[:,]?\s*)?my\s+([\w\s]{2,40}?)\s+is\s+(.+)$`), "self", ""},
	// "jane's email is jane@example.com" (checked before the = pattern below)
	{regexp.MustCompile(`(?i)^([\w][\w\s]{1,30}?)'s\s+([\w\s]{2,40}?)\s+is\s+(.+)$`), "", ""},
	// "remember: api_key = sk-..." / "set timezone = MST"
	{regexp.MustCompile(`(?i)^(?:remember[:,]?\s*|set\s+)?([\w\s]{2,30}?)\s*=\s*(.+)$`), "self", ""},
	// "call me John" / "please call me Dr. Smith"
	{regexp.MustCompile(`(?i)^(?:please\s+)?call me\s+(.+)$`), "self", "name"},
	// "I live in Denver"
	{regexp.MustCompile(`(?i)^i\s+live\s+in\s+(.+)$`), "self", "location"},
}

// twoValuePattern covers shapes where the key itself is derived from
// part of the match rather than a literal field name -- "I use
// neovim for Go" or "I prefer tabs over spaces" don't fit the single
// ([key] is [value]) template above, but still carry a real
// preference worth an exact lookup later. Checked only after
// factPatterns finds nothing, since these are looser (more prone to
// false positives on normal sentences).
type twoValuePattern struct {
	re        *regexp.Regexp
	keyPrefix string // key becomes keyPrefix + normalize(group 2)
}

var factPatternsTwoValue = []twoValuePattern{
	// "I use neovim for Go" -> self.tool_for_go = neovim
	{regexp.MustCompile(`(?i)^i\s+(?:use|prefer)\s+(.+?)\s+for\s+(.+)$`), "tool_for_"},
	// "I prefer tabs over spaces" -> self.prefers_over_spaces = tabs
	{regexp.MustCompile(`(?i)^i\s+prefer\s+(.+?)\s+over\s+(.+)$`), "prefers_over_"},
}

func normalize(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), " ", "_")
}

type Router struct {
	wikiThreshold int
}

// New builds a Router. threshold <= 0 uses DefaultWikiLengthThreshold.
func New(threshold int) *Router {
	if threshold <= 0 {
		threshold = DefaultWikiLengthThreshold
	}
	return &Router{wikiThreshold: threshold}
}

func (r *Router) RouteWrite(text string) WriteDecision {
	text = strings.TrimSpace(text)
	decision := WriteDecision{StoreInVector: true}

	for _, p := range factPatterns {
		m := p.re.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		var entity, key, value string
		switch {
		case p.fixedEntity != "" && p.fixedKey != "":
			entity, key, value = p.fixedEntity, p.fixedKey, m[1]
		case p.fixedEntity != "":
			entity, key, value = p.fixedEntity, m[1], m[2]
		default:
			entity, key, value = m[1], m[2], m[3]
		}
		decision.Facts = append(decision.Facts, ExtractedFact{
			Entity: normalize(entity),
			Key:    normalize(key),
			Value:  strings.TrimSuffix(strings.TrimSpace(value), "."),
		})
		break // first matching pattern wins
	}

	if len(decision.Facts) == 0 {
		for _, p := range factPatternsTwoValue {
			m := p.re.FindStringSubmatch(text)
			if m == nil {
				continue
			}
			decision.Facts = append(decision.Facts, ExtractedFact{
				Entity: "self",
				Key:    p.keyPrefix + normalize(m[2]),
				Value:  strings.TrimSuffix(strings.TrimSpace(m[1]), "."),
			})
			break
		}
	}

	if len(decision.Facts) == 0 && len(text) >= r.wikiThreshold {
		decision.SuggestWiki = true
		firstLine := strings.SplitN(text, "\n", 2)[0]
		firstLine = strings.TrimSpace(firstLine)
		if len(firstLine) > 60 {
			firstLine = firstLine[:60] + "..."
		}
		decision.WikiTitleHint = firstLine
	}

	return decision
}

var myFieldRe = regexp.MustCompile(`(?i)^(?:what(?:'s| is)\s+)?my\s+([\w\s]{2,40}?)\??$`)
var possessiveRe = regexp.MustCompile(`(?i)^([\w][\w\s]{1,30}?)'s\s+([\w\s]{2,40}?)\??$`)

func (r *Router) RouteRead(query string) ReadPlan {
	q := strings.TrimSpace(query)
	plan := ReadPlan{CheckVector: true, CheckWiki: true}

	if m := myFieldRe.FindStringSubmatch(q); m != nil {
		plan.CheckStructured = true
		plan.StructuredHint = [2]string{"self", normalize(m[1])}
		return plan
	}
	if m := possessiveRe.FindStringSubmatch(q); m != nil {
		plan.CheckStructured = true
		plan.StructuredHint = [2]string{normalize(m[1]), normalize(m[2])}
		return plan
	}
	return plan
}
