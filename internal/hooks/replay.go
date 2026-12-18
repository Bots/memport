package hooks

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Bots/memport/internal/redact"
)

// Prompts returns what the user typed in a Claude Code transcript, in
// order: the prompts the recall hook saw, to replay against a store.
func Prompts(transcriptPath string) ([]string, error) {
	msgs, err := readTranscript(transcriptPath)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range msgs {
		if m.role == "user" {
			out = append(out, m.text)
		}
	}
	return out, nil
}

// TranscriptSession is the session id a Claude Code transcript belongs
// to: its file name without .jsonl.
func TranscriptSession(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".jsonl")
}

// ReplayPrompt is what the recall hook injected for one prompt.
type ReplayPrompt struct {
	Prompt   string   `json:"prompt"`
	Memories int      `json:"memories"`
	Wiki     int      `json:"wiki"`
	Lines    []string `json:"lines,omitempty"`
}

// ReplayReport sums a replay: how much an agent would have been shown
// over a whole conversation.
type ReplayReport struct {
	Prompts  int            `json:"prompts"`
	Silent   int            `json:"silent"`
	Memories int            `json:"memories"`
	Wiki     int            `json:"wiki"`
	Results  []ReplayPrompt `json:"results"`
}

// Lines is everything injected, memories and wiki pages together.
func (r ReplayReport) Lines() int { return r.Memories + r.Wiki }

// Replay runs each prompt through recall, the function the prompt hook
// calls, and counts what it would have injected.
func Replay(prompts []string, recall func(string) (string, error)) (ReplayReport, error) {
	var rep ReplayReport
	for _, p := range prompts {
		// a pasted key stays out of the report and its baseline file
		r := ReplayPrompt{Prompt: redact.Text(p).Text}
		out, err := recall(p)
		if err != nil {
			return rep, fmt.Errorf("recall %q: %w", oneLine(r.Prompt, 60), err)
		}
		for _, l := range strings.Split(out, "\n") {
			switch {
			case strings.HasPrefix(l, "- wiki "):
				r.Wiki++
			case strings.HasPrefix(l, "- ("):
				r.Memories++
			default:
				continue
			}
			r.Lines = append(r.Lines, l)
		}
		rep.Prompts++
		rep.Memories += r.Memories
		rep.Wiki += r.Wiki
		if r.Memories+r.Wiki == 0 {
			rep.Silent++
		}
		rep.Results = append(rep.Results, r)
	}
	return rep, nil
}

// WriteReplay prints a report: one line per prompt with what it got,
// the injected lines too when verbose, then the totals.
func WriteReplay(w io.Writer, rep ReplayReport, verbose bool) {
	for _, r := range rep.Results {
		fmt.Fprintf(w, "%2d mem %d wiki  %s\n", r.Memories, r.Wiki, oneLine(r.Prompt, 70))
		if verbose {
			for _, l := range r.Lines {
				fmt.Fprintf(w, "       %s\n", oneLine(l, 160))
			}
		}
	}
	fmt.Fprintf(w, "\n%d prompts: %d lines injected (%d memories, %d wiki), %d got nothing\n",
		rep.Prompts, rep.Lines(), rep.Memories, rep.Wiki, rep.Silent)
}

// LoadReplay reads a report saved with --save.
func LoadReplay(path string) (ReplayReport, error) {
	var rep ReplayReport
	b, err := os.ReadFile(path)
	if err != nil {
		return rep, err
	}
	return rep, json.Unmarshal(b, &rep)
}

// ReplayGrowth is how much more a replay injects than a baseline may
// before CompareReplay calls it a regression: noise creeps back as a
// few extra lines spread over many prompts.
const ReplayGrowth = 0.10

// CompareReplay checks a replay against a baseline of the same
// prompts. It describes what changed and reports whether the total
// injected grew by more than ReplayGrowth. Prompts that went silent are
// listed but don't fail it: losing noise is the point, and a lost answer
// needs a person to judge.
func CompareReplay(w io.Writer, base, now ReplayReport) (regressed bool) {
	before := map[string]ReplayPrompt{}
	for _, r := range base.Results {
		before[r.Prompt] = r
	}
	var silenced, louder []string
	for _, r := range now.Results {
		b, ok := before[r.Prompt]
		if !ok {
			continue
		}
		n, m := r.Memories+r.Wiki, b.Memories+b.Wiki
		switch {
		case n == 0 && m > 0:
			silenced = append(silenced, fmt.Sprintf("  %d -> 0  %s", m, oneLine(r.Prompt, 70)))
		case n > m:
			louder = append(louder, fmt.Sprintf("  %d -> %d  %s", m, n, oneLine(r.Prompt, 70)))
		}
	}
	fmt.Fprintf(w, "baseline %d lines, now %d\n", base.Lines(), now.Lines())
	if len(louder) > 0 {
		fmt.Fprintf(w, "more lines:\n%s\n", strings.Join(louder, "\n"))
	}
	if len(silenced) > 0 {
		fmt.Fprintf(w, "now get nothing (check none lost a real answer):\n%s\n", strings.Join(silenced, "\n"))
	}
	limit := float64(base.Lines()) * (1 + ReplayGrowth)
	return float64(now.Lines()) > limit && now.Lines() > base.Lines()+1
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
