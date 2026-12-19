// Package chatimport reads what other assistants kept about you and turns
// it into memport memories: ChatGPT and Claude.ai data exports, Gemini
// activity from Google Takeout, old Claude Code transcripts, and plain
// lists of saved memories.
//
// Chats are stored the way a hook would have captured them, one turn at
// a time and dated when they happened, so recall treats them like any
// other conversation and ranks them below things saved on purpose.
// Saved memories (ChatGPT's memory, Claude's memory summary, custom
// instructions) are stored as notes, which recall ranks first.
package chatimport

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Bots/memport/internal/hooks"
	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/redact"
	"github.com/Bots/memport/internal/vectorstore"
)

// Turn is one exchange: what the user said and what came back.
type Turn struct {
	User, Assistant string
	At              time.Time
}

// Conversation is one chat, under the source its turns are stored with.
type Conversation struct {
	Source string
	Title  string
	Turns  []Turn
}

// Note is something an assistant kept about you on purpose.
type Note struct {
	Text   string
	Source string
	At     time.Time
}

// Export is everything read from one or more files.
type Export struct {
	Conversations []Conversation
	Notes         []Note
	Memories      []memory.ExportMemory // from a memport export, stored as they are
	Files         []string              // what was read, as "kind: name"
}

func (e *Export) add(o Export) {
	e.Conversations = append(e.Conversations, o.Conversations...)
	e.Notes = append(e.Notes, o.Notes...)
	e.Memories = append(e.Memories, o.Memories...)
	e.Files = append(e.Files, o.Files...)
}

// maxFile caps one file read into memory. A ChatGPT export with years
// of chats is a few hundred MB.
const maxFile = 2 << 30

// Read reads a file, folder or zip. notesSource names what a plain text
// list of memories came from ("chatgpt", say); it becomes import:<name>.
func Read(p, notesSource string) (Export, error) {
	st, err := os.Stat(p)
	if err != nil {
		return Export{}, err
	}
	var out Export
	switch {
	case st.IsDir():
		err = filepath.WalkDir(p, func(f string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "subagents" { // Claude Code's helper agents, not you talking
					return filepath.SkipDir
				}
				return nil
			}
			if !wanted(f, false) {
				return nil
			}
			e, err := readFile(f, notesSource)
			if errors.Is(err, errUnknown) {
				return nil // users.json, projects.json and the like
			}
			if err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
			out.add(e)
			return nil
		})
	case strings.EqualFold(filepath.Ext(p), ".zip"):
		out, err = readZip(p, notesSource)
	default:
		out, err = readFile(p, notesSource)
	}
	if err != nil {
		return Export{}, err
	}
	if len(out.Files) == 0 {
		return Export{}, fmt.Errorf("%s: nothing memport knows how to import (want a ChatGPT, Claude.ai or Google Takeout export, Claude Code .jsonl transcripts, or a .txt/.md list of memories)", p)
	}
	return out, nil
}

// wanted says whether a file in a folder or zip is worth opening: JSON,
// and in a folder Claude Code transcripts too.
func wanted(name string, inZip bool) bool {
	base := strings.ToLower(path.Base(filepath.ToSlash(name)))
	switch {
	case strings.HasSuffix(base, ".json"):
		return true // what it is comes from its contents; others are skipped
	case strings.HasSuffix(base, ".jsonl"):
		return !inZip && !strings.Contains(filepath.ToSlash(name), "/subagents/")
	}
	return false
}

func readZip(p, notesSource string) (Export, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return Export{}, err
	}
	defer zr.Close()
	var out Export
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !wanted(f.Name, true) {
			continue
		}
		if f.UncompressedSize64 > maxFile {
			return Export{}, fmt.Errorf("%s in %s is too big (%d MB)", f.Name, p, f.UncompressedSize64>>20)
		}
		rc, err := f.Open()
		if err != nil {
			return Export{}, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxFile))
		rc.Close()
		if err != nil {
			return Export{}, fmt.Errorf("%s in %s: %w", f.Name, p, err)
		}
		e, err := parse(f.Name, data, notesSource)
		if errors.Is(err, errUnknown) {
			continue
		}
		if err != nil {
			return Export{}, fmt.Errorf("%s in %s: %w", f.Name, p, err)
		}
		out.add(e)
	}
	return out, nil
}

func readFile(p, notesSource string) (Export, error) {
	if strings.EqualFold(filepath.Ext(p), ".jsonl") {
		turns, err := hooks.TranscriptTurns(p)
		if err != nil {
			return Export{}, err
		}
		c := Conversation{Source: "hook:claude-code:" + hooks.TranscriptSession(p)}
		for _, t := range turns {
			c.Turns = append(c.Turns, Turn{User: t.User, Assistant: t.Assistant, At: t.At})
		}
		if len(c.Turns) == 0 {
			return Export{}, nil // not a transcript, or an empty one
		}
		return Export{Conversations: []Conversation{c}, Files: []string{"claude code: " + filepath.Base(p)}}, nil
	}
	st, err := os.Stat(p)
	if err != nil {
		return Export{}, err
	}
	if st.Size() > maxFile {
		return Export{}, fmt.Errorf("too big (%d MB)", st.Size()>>20)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return Export{}, err
	}
	return parse(p, data, notesSource)
}

// errUnknown is a JSON file that isn't any export memport reads.
var errUnknown = errors.New("not something memport imports (want a ChatGPT, Claude.ai or Google Takeout export, a memport export, or a .txt/.md list of memories)")

// parse works out what a file is from its contents, not its name:
// exports get renamed.
func parse(name string, data []byte, notesSource string) (Export, error) {
	base := filepath.Base(filepath.FromSlash(name))
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return Export{}, nil
	}
	if trimmed[0] != '[' && trimmed[0] != '{' {
		switch strings.ToLower(filepath.Ext(base)) {
		case ".txt", ".md", ".markdown":
		default:
			return Export{}, errUnknown
		}
		if notesSource == "" {
			notesSource = "notes"
		}
		return Export{Notes: splitNotes(string(data), "import:"+notesSource, time.Time{}), Files: []string{"memory list: " + base}}, nil
	}
	if trimmed[0] == '{' {
		var bundle struct {
			Memories []memory.ExportMemory `json:"memories"`
		}
		if err := json.Unmarshal(trimmed, &bundle); err != nil {
			return Export{}, errUnknown
		}
		if bundle.Memories == nil {
			return Export{}, errUnknown
		}
		return Export{Memories: bundle.Memories, Files: []string{"memport export: " + base}}, nil
	}
	var probe []map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return Export{}, errUnknown // an array of something else
	}
	if len(probe) == 0 {
		return Export{}, nil
	}
	first := probe[0]
	has := func(k string) bool { _, ok := first[k]; return ok }
	var e Export
	var err error
	switch {
	case has("mapping"):
		e, err = parseChatGPT(trimmed)
		e.Files = []string{"chatgpt: " + base}
	case has("chat_messages"):
		e, err = parseClaudeAI(trimmed)
		e.Files = []string{"claude.ai: " + base}
	case has("conversations_memory") || has("project_memories"):
		e, err = parseClaudeMemories(trimmed)
		e.Files = []string{"claude.ai memory: " + base}
	case has("header") && has("time"):
		e, err = parseGemini(trimmed)
		if len(e.Conversations) > 0 {
			e.Files = []string{"gemini: " + base}
		}
	default:
		return Export{}, errUnknown
	}
	return e, err
}

// Report says what an import found and what it would store.
type Report struct {
	Conversations int
	Turns         int
	Kept          int            // turns worth storing
	Skipped       map[string]int // turns left out, by reason
	Notes         int
	Memories      int // pieces to store: notes plus turn chunks
	First, Last   time.Time
}

// Items turns an export into memories ready for Import: turns prepared
// and split exactly as a capture would be, secrets scrubbed before
// anything leaves this machine. Anything before since is left out.
func Items(e Export, since time.Time) ([]memory.ExportMemory, Report) {
	rep := Report{Skipped: map[string]int{}}
	var out []memory.ExportMemory
	seen := map[string]bool{}
	add := func(text, source string, at time.Time) {
		text = redact.Text(text).Text
		if seen[text] {
			return
		}
		seen[text] = true
		if !at.IsZero() {
			if rep.First.IsZero() || at.Before(rep.First) {
				rep.First = at
			}
			if at.After(rep.Last) {
				rep.Last = at
			}
		}
		out = append(out, memory.ExportMemory{Text: text, Source: source, Created: unix(at)})
	}
	for _, m := range e.Memories {
		at := time.Unix(0, int64(m.Created*1e9))
		if m.Created <= 0 {
			at = time.Time{}
		}
		if !since.IsZero() && !at.IsZero() && at.Before(since) {
			continue
		}
		add(m.Text, m.Source, at)
	}
	for _, n := range e.Notes {
		if !since.IsZero() && !n.At.IsZero() && n.At.Before(since) {
			continue
		}
		rep.Notes++
		add(n.Text, n.Source, n.At)
	}
	for _, c := range e.Conversations {
		counted := false
		for _, t := range c.Turns {
			if !since.IsZero() && t.At.Before(since) {
				continue
			}
			if !counted {
				rep.Conversations++
				counted = true
			}
			rep.Turns++
			text, why := hooks.Prepare(hooks.Turn(t.User, t.Assistant))
			if why != "" {
				rep.Skipped[why]++
				continue
			}
			rep.Kept++
			for _, chunk := range memory.ChunkTurn(redact.Text(text).Text) {
				add(chunk, c.Source, t.At)
			}
		}
	}
	rep.Memories = len(out)
	// oldest first, so a run cut short has stored a clean stretch of history
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created < out[j].Created })
	return out, rep
}

func unix(t time.Time) float64 {
	if t.IsZero() {
		return 0 // Import dates it now
	}
	return float64(t.UnixNano()) / 1e9
}

// Importer is a memport store that takes dated memories: a local
// PortableMemory or a remote server.
type Importer interface {
	Import(mems []memory.ExportMemory) (memory.ImportResult, error)
}

// Send stores items in batches, calling progress after each.
func Send(dst Importer, items []memory.ExportMemory, batch int, progress func(done, total int)) (added, skipped int, err error) {
	if batch <= 0 || batch > memory.MaxImportBatch {
		batch = memory.MaxImportBatch
	}
	for i := 0; i < len(items); i += batch {
		end := min(i+batch, len(items))
		res, err := dst.Import(items[i:end])
		if err != nil {
			return added, skipped, fmt.Errorf("after %d added: %w", added, err)
		}
		added += res.Added
		skipped += res.Skipped
		if progress != nil {
			progress(end, len(items))
		}
	}
	return added, skipped, nil
}

// Lister is a store that lists recent memories by source.
type Lister interface {
	Recent(limit int, sourcePrefix string) ([]vectorstore.Hit, error)
}

// SkipHooked drops the turns of Claude Code transcripts that memport's
// hook already captured live: everything from the session's first
// capture on. Matching texts would catch most of them, but turns saved
// by an older memport were split differently and would come in twice.
// It returns how many turns were dropped.
func SkipHooked(e *Export, st Lister) (int, error) {
	dropped := 0
	for i := range e.Conversations {
		c := &e.Conversations[i]
		if !strings.HasPrefix(c.Source, "hook:claude-code:") {
			continue
		}
		hits, err := st.Recent(500, c.Source)
		if err != nil {
			return dropped, err
		}
		if len(hits) == 0 {
			continue
		}
		first := hits[0].Created
		for _, h := range hits {
			if h.Created.Before(first) {
				first = h.Created
			}
		}
		// a turn is captured when it ends, and it ends when the next
		// prompt is sent: keep the ones over before the first capture
		var kept []Turn
		for j, t := range c.Turns {
			ended := j+1 < len(c.Turns) && !c.Turns[j+1].At.IsZero() && !c.Turns[j+1].At.After(first)
			if ended || t.At.IsZero() {
				kept = append(kept, t)
			} else {
				dropped++
			}
		}
		c.Turns = kept
	}
	return dropped, nil
}
