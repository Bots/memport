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

const WikiLengthThreshold = 280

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
}

var factPatterns = []factPattern{
	// "my favorite color is blue" / "remember my birthday is june 3rd"
	{regexp.MustCompile(`(?i)^(?:remember(?:\s+that)?[:,]?\s*)?my\s+([\w\s]{2,40}?)\s+is\s+(.+)$`), "self"},
	// "jane's email is jane@example.com" (checked before the = pattern below)
	{regexp.MustCompile(`(?i)^([\w][\w\s]{1,30}?)'s\s+([\w\s]{2,40}?)\s+is\s+(.+)$`), ""},
	// "remember: api_key = sk-..." / "set timezone = MST"
	{regexp.MustCompile(`(?i)^(?:remember[:,]?\s*|set\s+)?([\w\s]{2,30}?)\s*=\s*(.+)$`), "self"},
}

func normalize(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), " ", "_")
}

type Router struct{}

func New() *Router { return &Router{} }

func (r *Router) RouteWrite(text string) WriteDecision {
	text = strings.TrimSpace(text)
	decision := WriteDecision{StoreInVector: true}

	for _, p := range factPatterns {
		m := p.re.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		var entity, key, value string
		if p.fixedEntity != "" {
			entity, key, value = p.fixedEntity, m[1], m[2]
		} else {
			entity, key, value = m[1], m[2], m[3]
		}
		decision.Facts = append(decision.Facts, ExtractedFact{
			Entity: normalize(entity),
			Key:    normalize(key),
			Value:  strings.TrimSuffix(strings.TrimSpace(value), "."),
		})
		break // first matching pattern wins
	}

	if len(decision.Facts) == 0 && len(text) >= WikiLengthThreshold {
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
