package chatimport

import (
	"regexp"
	"strings"
	"time"
)

// minNote drops lines too short to say anything ("Notes:", "Work").
const minNote = 15

// listMark is a bullet or number in front of a list item.
var listMark = regexp.MustCompile(`^\s*(?:[-*•]|\d+[.)])\s+`)

// splitNotes turns a list of memories into one note each: ChatGPT's
// "Manage memories" page copied out, its saved-memory context, Claude's
// memory summary, or an answer to "list everything you know about me".
// Items are lines or list entries; a line that carries on an item
// without a mark of its own is joined to it. Headings are dropped, and
// "## Work" style headings are kept as context in front of each item
// under them.
func splitNotes(text, source string, at time.Time) []Note {
	var out []Note
	var cur []string
	heading := ""
	flush := func() {
		t := strings.TrimSpace(strings.Join(cur, " "))
		cur = nil
		if len(t) < minNote {
			return
		}
		when := at
		if m := memDate.FindStringSubmatch(t); m != nil {
			if d, err := time.Parse("2006-01-02", m[1]); err == nil {
				when = d.Add(12 * time.Hour) // midday UTC: the same date in every timezone
			}
			t = strings.TrimSpace(t[len(m[0]):])
		}
		if heading != "" && !strings.Contains(strings.ToLower(t), strings.ToLower(heading)) {
			t = heading + ": " + t
		}
		out = append(out, Note{Text: t, Source: source, At: when})
	}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			flush()
		case strings.HasPrefix(trimmed, "#"):
			flush()
			heading = strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		case listMark.MatchString(line):
			flush()
			cur = append(cur, strings.TrimSpace(listMark.ReplaceAllString(line, "")))
		case len(cur) > 0 && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			cur = append(cur, trimmed) // an item wrapped onto the next line
		default:
			flush()
			cur = append(cur, trimmed)
		}
	}
	flush()
	return out
}
