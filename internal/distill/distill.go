// Package distill turns captured chat turns into short facts. A store
// that is mostly raw conversation makes recall dig through chatter: the
// answer to "where do disk alerts go" sits in the middle of an 800-char
// piece of a long reply. A fact saying it in one line is found first,
// and is kept as a saved note, which recall already ranks above
// captures.
//
// The facts come from a language model: memport hands each session's
// new turns to a command (claude -p by default) and stores the "- "
// lines it prints. Nothing runs unless a person runs memport distill.
package distill

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/vectorstore"
)

// Store is what distill needs from a memport store, local or remote.
type Store interface {
	Recent(limit int, sourcePrefix string) ([]vectorstore.Hit, error)
	Import(mems []memory.ExportMemory) (memory.ImportResult, error)
}

// Prefix marks facts; a fact's source is Prefix plus the source of the
// turns it came from.
const Prefix = vectorstore.FactPrefix

// FactSource is where facts from a session's turns are stored.
func FactSource(turnSource string) string { return Prefix + turnSource }

// capturedPrefixes are the sources whose turns get distilled. Claude
// Code's pre-compact archives repeat turns already captured, so they're
// left out.
var capturedPrefixes = []string{"hook:claude-code:", "hermes:"}

// scan is how many recent memories per prefix are looked at: the
// server's API answers at most 500. Run distill regularly and it only
// ever needs the newest.
const scan = 500

// batchChars caps the turns sent in one request, so a long session goes
// in several and none overflows a small model.
const batchChars = 24000

// Session is one conversation's turns that have no facts yet.
type Session struct {
	Source string
	Turns  []vectorstore.Hit // oldest first; pieces of a long turn in order
}

// Pending finds the sessions with turns newer than done[source] (the last
// id distilled), leaving out any with a turn in the last quiet: a session
// still going is distilled once it has settled.
func Pending(st Store, done map[string]int64, quiet time.Duration, now time.Time) ([]Session, error) {
	by := map[string][]vectorstore.Hit{}
	for _, p := range capturedPrefixes {
		hits, err := st.Recent(scan, p)
		if err != nil {
			return nil, err
		}
		for _, h := range hits {
			if strings.HasSuffix(h.Source, ":pre-compact") || h.ID <= done[h.Source] {
				continue
			}
			by[h.Source] = append(by[h.Source], h)
		}
	}
	var out []Session
	for src, turns := range by {
		sort.Slice(turns, func(i, j int) bool { return turns[i].ID < turns[j].ID })
		if now.Sub(turns[len(turns)-1].Created) < quiet {
			continue
		}
		out = append(out, Session{Source: src, Turns: turns})
	}
	// oldest conversations first, so a run cut short leaves the newest
	sort.Slice(out, func(i, j int) bool { return out[i].Turns[0].ID < out[j].Turns[0].ID })
	return out, nil
}

// Batches splits a session's turns into requests of at most batchChars.
func Batches(turns []vectorstore.Hit) [][]vectorstore.Hit {
	var out [][]vectorstore.Hit
	var cur []vectorstore.Hit
	size := 0
	for _, t := range turns {
		if len(cur) > 0 && size+len(t.Text) > batchChars {
			out = append(out, cur)
			cur, size = nil, 0
		}
		cur = append(cur, t)
		size += len(t.Text)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// Prompt asks for the durable facts in turns, given the facts already
// kept from earlier turns of the same session.
func Prompt(turns []vectorstore.Hit, known []string) string {
	var b strings.Builder
	b.WriteString(`Below are turns from one conversation between a user and an AI agent, with the date of each.
List the facts in them worth remembering in future conversations: decisions and why, how things are set up, where things live, names, versions, commands that work, the user's preferences, what was fixed and how.

Rules:
- One fact per line, starting with "- ". Nothing else in your answer.
- Each fact stands alone: name the project or tool it is about, so it makes sense without this conversation.
- At most 40 words each. State it as true now; if it may change, say as of when.
- When a later turn changes an earlier answer, give only the later one.
- Leave out chit-chat, work in progress that went nowhere, and anything only true for that moment.
- Never include passwords, API keys, tokens or other secrets.
- If there is nothing worth keeping, answer exactly NONE.
`)
	if len(known) > 0 {
		b.WriteString("\nAlready kept from earlier in this conversation (don't repeat these; do give a fact again if it changed):\n")
		for _, k := range known {
			b.WriteString("- " + oneLine(k) + "\n")
		}
	}
	b.WriteString("\nTurns:\n")
	for _, t := range turns {
		fmt.Fprintf(&b, "\n[%s]\n%s\n", t.Created.Format("2006-01-02"), strings.TrimSpace(t.Text))
	}
	return b.String()
}

// maxFact drops lines too long to be one fact: a model that ignored the
// format and pasted a paragraph.
const maxFact = 400

// Parse reads the facts out of a model's answer: its "- " lines.
func Parse(answer string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range strings.Split(answer, "\n") {
		l = strings.TrimSpace(l)
		f, ok := strings.CutPrefix(l, "- ")
		if !ok {
			if f, ok = strings.CutPrefix(l, "* "); !ok {
				continue
			}
		}
		f = strings.TrimSpace(f)
		if len(f) < 15 || len(f) > maxFact || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// Extractor sends a prompt to a language model and returns its answer.
type Extractor func(prompt string) (string, error)

// Report is what one run did.
type Report struct {
	Sessions, Batches int
	Found             int // facts the model gave
	Stored            int // of those, new to the store
}

// Run distills sessions in order, storing each batch's facts (dated at
// that batch's last turn) and recording progress in done as it goes, so
// an error midway keeps what was finished. With dryRun nothing is
// stored and done is left alone.
func Run(st Store, sessions []Session, extract Extractor, dryRun bool, w io.Writer, done map[string]int64) (Report, error) {
	var rep Report
	for _, s := range sessions {
		known, err := st.Recent(scan, FactSource(s.Source))
		if err != nil {
			return rep, err
		}
		var knownText []string
		for i := len(known) - 1; i >= 0; i-- { // oldest first
			knownText = append(knownText, known[i].Text)
		}
		fmt.Fprintf(w, "%s: %d turns\n", s.Source, len(s.Turns))
		rep.Sessions++
		for _, batch := range Batches(s.Turns) {
			answer, err := extract(Prompt(batch, knownText))
			if err != nil {
				return rep, fmt.Errorf("%s: %w", s.Source, err)
			}
			rep.Batches++
			facts := Parse(answer)
			rep.Found += len(facts)
			last := batch[len(batch)-1]
			for _, f := range facts {
				fmt.Fprintf(w, "  - %s\n", f)
			}
			if !dryRun && len(facts) > 0 {
				mems := make([]memory.ExportMemory, len(facts))
				for i, f := range facts {
					mems[i] = memory.ExportMemory{Text: f, Source: FactSource(s.Source), Created: float64(last.Created.UnixNano()) / 1e9}
				}
				res, err := st.Import(mems)
				if err != nil {
					return rep, fmt.Errorf("%s: storing facts: %w", s.Source, err)
				}
				rep.Stored += res.Added
			}
			knownText = append(knownText, facts...)
			if !dryRun {
				done[s.Source] = last.ID
			}
		}
	}
	return rep, nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
