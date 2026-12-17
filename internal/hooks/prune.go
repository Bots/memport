package hooks

import (
	"strings"

	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/vectorstore"
)

// Pruned is one stored capture prune would remove, and why.
type Pruned struct {
	ID      int64  `json:"id"`
	Source  string `json:"source"`
	Reason  string `json:"reason"`
	Preview string `json:"preview"`
}

// Prune applies today's capture filters to what's already stored: old
// versions kept non-answers, small talk, pasted dumps and copies that
// Capture now skips. Only automatic captures are looked at, never
// memories someone saved on purpose. Unless dryRun, each goes to the
// trash, restorable for vectorstore.TrashDays.
func Prune(mem *memory.PortableMemory, dryRun bool) ([]Pruned, error) {
	chunks, err := mem.Vector.All()
	if err != nil {
		return nil, err
	}
	out := []Pruned{}
	for _, c := range chunks {
		if !vectorstore.Captured(c.Source) {
			continue
		}
		why := pruneReason(c.Text)
		if why == "" {
			continue
		}
		out = append(out, Pruned{ID: c.ID, Source: c.Source, Reason: why, Preview: truncate(strings.Join(strings.Fields(c.Text), " "), 120)})
	}
	dups, err := mem.Vector.NearDuplicates(vectorstore.DuplicateCosine)
	if err != nil {
		return nil, err
	}
	already := map[int64]bool{}
	for _, p := range out {
		already[p.ID] = true
	}
	for _, d := range dups {
		if already[d.ID] || !vectorstore.Captured(d.Source) {
			continue
		}
		out = append(out, Pruned{ID: d.ID, Source: d.Source, Reason: "copy of #" + itoa(d.Of), Preview: truncate(strings.Join(strings.Fields(d.Text), " "), 120)})
	}
	if dryRun {
		return out, nil
	}
	for _, p := range out {
		if _, err := mem.ForgetBy(p.ID, "prune"); err != nil {
			return out, err
		}
	}
	return out, nil
}

// pruneReason is notWorthKeeping for a stored chunk, which may be a
// piece of a longer turn: a piece that's all paste, from before pastes
// were stripped, goes too.
func pruneReason(text string) string {
	if why := notWorthKeeping(text); why != "" {
		return why
	}
	rest := StripPastes(text)
	// a chunk cut from the middle of a paste has only one of the tags
	if i := strings.Index(rest, "<pasted_content"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.Index(rest, "</pasted_content"); i >= 0 {
		rest = rest[i:]
		if j := strings.Index(rest, ">"); j >= 0 {
			rest = rest[j+1:]
		}
	}
	if rest != text && len(strings.Fields(rest)) < 8 {
		return "pasted text"
	}
	return ""
}

func itoa(n int64) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{digits[n%10]}, b...)
		n /= 10
	}
	return string(b)
}
