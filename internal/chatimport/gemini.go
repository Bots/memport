package chatimport

import (
	"encoding/json"
	"html"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Gemini has no export of its own: Google Takeout's "My Activity",
// Gemini Apps, gives MyActivity.json, one entry per prompt with the
// reply as HTML. Entries carry no chat id, so each day's prompts are
// grouped as one conversation.
type geminiActivity struct {
	Header   string    `json:"header"`
	Title    string    `json:"title"`
	Time     time.Time `json:"time"`
	Products []string  `json:"products"`
	SafeHTML []struct {
		HTML string `json:"html"`
	} `json:"safeHtmlItem"`
}

func parseGemini(data []byte) (Export, error) {
	var acts []geminiActivity
	if err := json.Unmarshal(data, &acts); err != nil {
		return Export{}, err
	}
	sort.SliceStable(acts, func(i, j int) bool { return acts[i].Time.Before(acts[j].Time) })
	byDay := map[string]*Conversation{}
	var order []string
	for _, a := range acts {
		if !isGemini(a) {
			continue
		}
		prompt, ok := strings.CutPrefix(a.Title, "Prompted ")
		if !ok || strings.TrimSpace(prompt) == "" {
			continue
		}
		var reply []string
		for _, h := range a.SafeHTML {
			if t := htmlText(h.HTML); t != "" {
				reply = append(reply, t)
			}
		}
		day := a.Time.UTC().Format("2006-01-02")
		c := byDay[day]
		if c == nil {
			c = &Conversation{Source: "gemini:" + day, Title: "Gemini, " + day}
			byDay[day] = c
			order = append(order, day)
		}
		c.Turns = append(c.Turns, Turn{User: strings.TrimSpace(prompt), Assistant: strings.Join(reply, "\n\n"), At: a.Time})
	}
	var out Export
	for _, d := range order {
		out.Conversations = append(out.Conversations, *byDay[d])
	}
	return out, nil
}

func isGemini(a geminiActivity) bool {
	h := strings.ToLower(a.Header)
	if strings.Contains(h, "gemini") || strings.Contains(h, "bard") {
		return true
	}
	for _, p := range a.Products {
		if p := strings.ToLower(p); strings.Contains(p, "gemini") || strings.Contains(p, "bard") {
			return true
		}
	}
	return false
}

var (
	htmlBreak = regexp.MustCompile(`(?i)<\s*(br\s*/?|/p|/li|/h[1-6]|/div|/tr|/pre)\s*>`)
	htmlItem  = regexp.MustCompile(`(?i)<\s*li[^>]*>`)
	htmlTag   = regexp.MustCompile(`<[^>]*>`)
	blankRuns = regexp.MustCompile(`\n{3,}`)
)

// htmlText is the readable text of a reply: tags out, lines kept.
func htmlText(s string) string {
	s = htmlBreak.ReplaceAllString(s, "\n")
	s = htmlItem.ReplaceAllString(s, "- ")
	s = htmlTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(blankRuns.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}
