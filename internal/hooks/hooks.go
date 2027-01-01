// Package hooks holds the agent-side glue for automatic memory: turn
// capture after each reply, recall before each prompt, and an archive
// of the transcript tail before an agent compresses its context.
//
// The CLI exposes it as `memport hook ...` (what agents call) and
// `memport hooks install ...` (one-time wiring). Everything here is
// built to never get in an agent's way: callers treat every error as
// "skip this time" and exit 0.
package hooks

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Bots/memport/internal/memory"
	"github.com/Bots/memport/internal/vectorstore"
	"github.com/Bots/memport/internal/wiki"
)

const (
	// MaxCaptureChars caps what one turn (or compression tail)
	// contributes. On 1,046 real Claude Code turns 4000 cut two; this
	// cuts none.
	MaxCaptureChars = 8000
	// maxRecallChars caps one memory handed to the agent. A stored piece
	// is at most this long (chunkTurn), so memories arrive whole; at 400
	// most of a piece's answer was cut off after its question.
	maxRecallChars = 1200
	// minCaptureChars skips "ok" / "thanks" / "yes" turns.
	minCaptureChars = 40
	// DefaultMinScore drops weak vector hits from injected context.
	// Junk context is worse than none: the model may act on it.
	DefaultMinScore = 0.25
	// StaleUnreviewedDays: after this long without review, auto-filed
	// wiki pages are left out of automatic (hook) recall.
	StaleUnreviewedDays = 14
)

// Turn formats one exchange the way every integration stores it.
func Turn(user, assistant string) string {
	user, assistant = strings.TrimSpace(user), strings.TrimSpace(assistant)
	var b strings.Builder
	if user != "" {
		b.WriteString("User: " + user)
	}
	if assistant != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("Assistant: " + assistant)
	}
	return b.String()
}

// CaptureResult says what Capture did, for logs and tests.
type CaptureResult struct {
	Stored   bool
	Skipped  string // reason when not stored
	Redacted []string
}

// Capture stores text as automatic memory, unless capture is paused
// or the text is too trivial to be worth a chunk.
func Capture(mem *memory.PortableMemory, text, source string) (CaptureResult, error) {
	text = strings.TrimSpace(text)
	if mem.CapturePaused() {
		return CaptureResult{Skipped: "capture paused"}, nil
	}
	text, why := Prepare(text)
	if why != "" {
		return CaptureResult{Skipped: why}, nil
	}
	res, err := mem.Remember(text, source)
	if err != nil {
		return CaptureResult{}, err
	}
	return CaptureResult{Stored: res.Stored, Skipped: res.Reason, Redacted: res.Redacted}, nil
}

// Prepare gets a turn ready to store the way every capture does: pastes
// cut out, long turns cut to MaxCaptureChars, and turns not worth
// keeping turned away with the reason why. Importers use it too, so an
// imported turn matches the one a hook already captured.
func Prepare(text string) (kept, skipped string) {
	text = strings.TrimSpace(StripPastes(strings.TrimSpace(text)))
	if len(text) < minCaptureChars {
		return "", "trivial"
	}
	if why := notWorthKeeping(text); why != "" {
		return "", why
	}
	if len(text) > MaxCaptureChars {
		text = keepEnds(text, MaxCaptureChars)
	}
	return text, ""
}

// pasteBlock matches text a user pasted into the chat, as Claude Code
// marks it. A paste is usually a log, a JSON dump or a terminal
// session: stored, it buries the conversation around it.
var pasteBlock = regexp.MustCompile(`(?s)<pasted_content[^>]*>.*?</pasted_content[^>]*>`)

// StripPastes replaces pasted blocks with a short note, keeping the
// words around them.
func StripPastes(text string) string {
	return pasteBlock.ReplaceAllStringFunc(text, func(m string) string {
		return fmt.Sprintf("[pasted text, %d chars, not kept]", len(m))
	})
}

// blobRatio: below this share of letters and whitespace, text is a
// dump (JSON, progress bars, hashes) rather than something said. On
// real memories prose sits around 0.9 and every one under 0.6 was junk.
const blobRatio = 0.6

// LooksLikeBlob says whether s is mostly symbols and digits.
func LooksLikeBlob(s string) bool {
	n, words := 0, 0
	for _, r := range s {
		n++
		if unicode.IsLetter(r) || unicode.IsSpace(r) {
			words++
		}
	}
	return n >= 80 && float64(words)/float64(n) < blobRatio
}

// isContextSummary spots a piece of the recap Claude Code writes when a
// session runs out of context, stored by versions that captured it.
func isContextSummary(text string) bool {
	return strings.Contains(text, "<tools-used-before-summary>") ||
		strings.Contains(text, "This session is being continued from a previous conversation that ran out of context")
}

// splitTurn undoes Turn. ok is false for text not in that shape (a
// compaction tail, a hand-made capture), which is then kept as is.
func splitTurn(text string) (user, assistant string, ok bool) {
	rest, found := strings.CutPrefix(text, "User: ")
	if !found {
		return "", "", false
	}
	user, assistant, found = strings.Cut(rest, "\n\nAssistant: ")
	if !found {
		return "", "", false
	}
	return strings.TrimSpace(user), strings.TrimSpace(assistant), true
}

// nonAnswers start a reply that says the assistant didn't know. Stored,
// such a turn only echoes the question back at the next one, often
// above the note that does answer it.
var nonAnswers = []string{
	"no idea", "still no idea", "i don't know", "i do not know", "i'm not sure",
	"i am not sure", "not sure", "i can't tell", "i cannot tell", "i have no way",
	"i don't have", "i do not have", "nothing in memory", "no clue", "dunno",
}

// Replies longer than these are real work, whatever their first words.
const (
	maxNonAnswerChars = 400
	maxSmallTalkChars = 100
	maxSmallTalkWords = 2
)

// NotWorthKeeping says why a captured turn isn't worth storing, or ""
// to keep it: a dump of symbols, a reply that only says it didn't know,
// or small talk ("yo" / "Hey, what do you need?") where both sides are
// short.
func NotWorthKeeping(text string) string { return notWorthKeeping(text) }

func notWorthKeeping(text string) string {
	if LooksLikeBlob(text) {
		return "mostly symbols, not words"
	}
	if isContextSummary(text) {
		return "context summary"
	}
	if strings.HasPrefix(text, "User: <task-notification") {
		return "task notification"
	}
	user, assistant, ok := splitTurn(text)
	if !ok || assistant == "" {
		return ""
	}
	if len(assistant) <= maxNonAnswerChars {
		lead := strings.ToLower(strings.TrimLeft(assistant, " *_#>-\"'`"))
		lead = strings.ReplaceAll(lead, "’", "'")
		for _, p := range nonAnswers {
			if strings.HasPrefix(lead, p) {
				return "no answer in reply"
			}
		}
	}
	// a short question can still get a short, useful answer ("web
	// port?" "7417"): only question-free small talk is dropped
	if len(strings.Fields(user)) <= maxSmallTalkWords && !strings.Contains(user, "?") && len(assistant) <= maxSmallTalkChars {
		return "small talk"
	}
	return ""
}

// RecallContext returns a block ready to inject before a reply, or ""
// when nothing relevant enough was found. Unlike RecallResult.AsText
// it never says "(nothing found)": an empty hook output means the
// agent's prompt is untouched.
func RecallContext(mem *memory.PortableMemory, query string, topK int, minScore float32) (string, error) {
	return RecallContextSkipping(mem, query, topK, minScore, "")
}

// RecallContextSkipping is RecallContext leaving out memories whose
// source starts with skipSource: the agent's own session, whose turns
// are already in its context. Recalling them only repeated, minutes
// later, what the model had just said.
func RecallContextSkipping(mem *memory.PortableMemory, query string, topK int, minScore float32, skipSource string) (string, error) {
	return RecallContextIn(mem, query, topK, minScore, skipSource, time.Local)
}

// RecallContextIn is RecallContextSkipping with memory dates written in
// loc: a server runs in UTC, and its user's evening turns were dated
// the next day.
func RecallContextIn(mem *memory.PortableMemory, query string, topK int, minScore float32, skipSource string, loc *time.Location) (string, error) {
	query = strings.TrimSpace(query)
	if len(query) < 3 || IsAcknowledgement(query) {
		return "", nil
	}
	fetch := topK
	if skipSource != "" {
		fetch += skipExtra
	}
	res, err := mem.Recall(query, fetch)
	if err != nil {
		return "", err
	}
	command := isCommand(query)
	hits := res.VectorHits[:0:0]
	for _, h := range res.VectorHits {
		// the session's own turns, and facts distilled from them
		if skipSource != "" && (strings.HasPrefix(h.Source, skipSource) || strings.HasPrefix(h.Source, vectorstore.FactPrefix+skipSource)) {
			continue
		}
		// a command's words match old turns that answered the same
		// command about another branch on another day ("merged" found
		// "your local master now has PR #18"); saved notes and facts
		// that share its words still count
		if command && vectorstore.Captured(h.Source) {
			continue
		}
		if len(hits) < topK {
			hits = append(hits, h)
		}
	}
	var lines []string
	top := float32(0)
	for _, h := range hits {
		// the best score, wherever PreferNewer put it
		if h.Score > top {
			top = h.Score
		}
	}
	for _, h := range hits {
		// unasked context must stand out from the store's typical match,
		// not just clear a score that means different things per model
		if !h.Relevant(top, minScore) {
			continue
		}
		text := strings.Join(strings.Fields(h.Text), " ")
		if q, ok := mem.Vector.TurnQuestion(h); ok {
			// a piece from the middle of an answer, stored before pieces
			// carried their question: say what it answered, and start it
			// on a word
			text = "User: " + memory.ShortenAtWord(strings.Join(strings.Fields(q), " "), 160) + " Assistant: […] " + fromWord(text)
		}
		lines = append(lines, fmt.Sprintf("- (%s, %.2f) %s", h.Created.In(loc).Format("2006-01-02"), h.Score, truncate(text, maxRecallChars)))
	}
	lines = append(lines, wikiLines(res.WikiMatches)...)
	if len(lines) == 0 {
		return "", nil
	}
	return recallHeader + strings.Join(lines, "\n"), nil
}

const recallHeader = "Relevant memories from memport (saved in earlier sessions, possibly by other agents; may be out of date):\n"

// fromWord drops a leading partial word: old pieces began wherever a
// byte count fell ("ngs you tell Hermes"). A piece starting with a
// capital, a digit or markup is left alone.
func fromWord(s string) string {
	r, _ := utf8.DecodeRuneInString(s)
	if !unicode.IsLower(r) {
		return s
	}
	if i := strings.IndexByte(s, ' '); i > 0 && i < 30 {
		return s[i+1:]
	}
	return s
}

// isCommand reports whether prompt is a short instruction about the
// work in front of the agent ("Push and open PR", "merged", "Delete
// it", "Sounds good, commit"): no question, and only acknowledgement and
// workflow words. What it means depends on the conversation it's in,
// not on anything stored.
func isCommand(prompt string) bool {
	if strings.Contains(prompt, "?") {
		return false
	}
	words := strings.FieldsFunc(strings.ToLower(prompt), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	if len(words) == 0 || len(words) > maxCommandWords {
		return false
	}
	for _, w := range words {
		if w = strings.Trim(w, "'"); !ackWords[w] && !commandWords[w] {
			return false
		}
	}
	return true
}

// maxCommandWords: a command is at most this many words.
const maxCommandWords = 6

// commandWords are the words of instructions about the work at hand.
var commandWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`merge merged push pushed pull pr prs open opened commit committed delete deleted
		remove removed branch rebase deploy deployed ship shipped release tag close closed approve approved
		revert reverted run rerun test tests build rebuild install restart it them one both everything`) {
		commandWords[w] = true
	}
}

// skipExtra is how many more hits are fetched when some will be left
// out as the agent's own session, so the rest can still fill topK.
const skipExtra = 10

// ackWords are the words of a reply that only answers the assistant:
// "yes, do that", "k done", "saved it". A prompt made only of them has
// nothing to look up, and recall on it found whatever shared a word.
var ackWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`yes yeah yep yup ya ok okay k kk sure fine cool nice great good perfect
		ship thanks thank thx ty no nope nah not yet now later soon please pls go ahead do it that this those these
		done did i we you just all set right correct agreed sounds looks lgtm works worked fixed saved replaced
		keep for the a an and so then alright got continue proceed same again`) {
		ackWords[w] = true
	}
}

// cannedPrompts are messages an app sends for the user, word for word:
// recall on one only found another session's reply to the same words.
var cannedPrompts = map[string]bool{
	"Something went wrong while you were working. Please continue from where you left off.": true,
	"Continue from where you left off.":                                                     true,
}

// IsAcknowledgement reports whether prompt is a short reply with
// nothing in it to recall on: at most six words, all from ackWords, and
// no question.
func IsAcknowledgement(prompt string) bool {
	if cannedPrompts[strings.TrimSpace(prompt)] {
		return true
	}
	if strings.Contains(prompt, "?") {
		return false
	}
	words := strings.FieldsFunc(strings.ToLower(prompt), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	if len(words) == 0 || len(words) > 6 {
		return false
	}
	for _, w := range words {
		if !ackWords[strings.Trim(w, "'")] {
			return false
		}
	}
	return true
}

// wikiLines formats up to three wiki matches for a recall block.
func wikiLines(matches []wiki.SearchResult) []string {
	var lines []string
	for _, w := range matches {
		if len(lines) == 3 {
			break
		}
		if !pushWorthy(w) {
			continue
		}
		// An unreviewed page nobody has looked at for weeks stops being
		// pushed into every prompt: if the review queue is ignored, its
		// pages fade instead of being read forever with a label nobody
		// notices. They stay on the Review page and in explicit recall.
		if w.Unreviewed && w.AgeDays > StaleUnreviewedDays {
			continue
		}
		where := w.Category + "/" + w.Slug
		if label := w.TrustLabel(); label != "" {
			where += " (" + label + ")"
		}
		lines = append(lines, fmt.Sprintf("- wiki %s: %s", where, truncate(strings.TrimSpace(w.Line), 200)))
	}
	return lines
}

// pushWorthy is the bar a wiki match must clear to go into a prompt
// nobody asked about, higher than an explicit search's:
//   - the line shown must hold two of the query's words (or its only
//     one; a quarter of them for a long prompt): a page sharing one
//     common word somewhere ("saved", "testing") was most of what got
//     injected before;
//   - an unreviewed auto-filed query page is left out. Those are
//     captured turns filed as notes, so their text is already a memory,
//     recalled by meaning and ranked with the rest.
func pushWorthy(w wiki.SearchResult) bool {
	need := 2
	if long := (w.Keywords + 3) / 4; long > need {
		need = long // a long prompt (a pasted error) shares two words with too much
	}
	if w.Keywords < need {
		need = w.Keywords
	}
	if need == 0 || w.LineHits < need {
		return false
	}
	return !(w.Unreviewed && w.Category == "queries")
}

// keepEnds shortens s to about n bytes by cutting from the middle: the
// start of a turn holds the question, the end the answer's conclusion.
func keepEnds(s string, n int) string {
	if len(s) <= n {
		return s
	}
	const gap = "\n[…]\n"
	head := n * 2 / 5
	tail := n - head - len(gap)
	for head > 0 && (s[head]&0xC0) == 0x80 {
		head--
	}
	start := len(s) - tail
	for start < len(s) && (s[start]&0xC0) == 0x80 {
		start++
	}
	return s[:head] + gap + s[start:]
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// don't cut a UTF-8 sequence in half
	for n > 0 && n < len(s) && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n] + "..."
}

// ---- Claude Code -------------------------------------------------

// ClaudeInput is the subset of Claude Code's hook stdin we use.
type ClaudeInput struct {
	SessionID            string `json:"session_id"`
	TranscriptPath       string `json:"transcript_path"`
	HookEventName        string `json:"hook_event_name"`
	Prompt               string `json:"prompt"`
	StopHookActive       bool   `json:"stop_hook_active"`
	LastAssistantMessage string `json:"last_assistant_message"`
}

// ReadClaudeInput decodes a hook payload.
func ReadClaudeInput(r io.Reader) (ClaudeInput, error) {
	var in ClaudeInput
	err := json.NewDecoder(io.LimitReader(r, 10<<20)).Decode(&in)
	return in, err
}

type transcriptEntry struct {
	Type      string    `json:"type"`
	IsMeta    bool      `json:"isMeta"`
	Timestamp time.Time `json:"timestamp"`
	// IsCompactSummary marks the summary Claude Code writes when a
	// session runs out of context: its own recap, not something the user
	// said, and long enough to bury the turns around it.
	IsCompactSummary bool `json:"isCompactSummary"`
	Message          struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type msg struct {
	role, text string
	at         time.Time
}

// readTranscript returns the user/assistant text of a Claude Code
// transcript (JSONL), dropping tool calls, tool results, thinking,
// meta entries and slash-command plumbing.
func readTranscript(path string) ([]msg, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []msg
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		var e transcriptEntry
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.IsMeta || e.IsCompactSummary {
			continue
		}
		if e.Type != "user" && e.Type != "assistant" {
			continue
		}
		text := strings.TrimSpace(contentText(e.Message.Content))
		if text == "" {
			continue
		}
		if e.Type == "user" && strings.HasPrefix(text, "<") &&
			(strings.HasPrefix(text, "<command-") || strings.HasPrefix(text, "<local-command") || strings.HasPrefix(text, "<system-reminder") ||
				strings.HasPrefix(text, "<task-notification")) { // a background task finishing, not the user
			continue
		}
		if e.Type == "user" && strings.HasPrefix(text, "[Request interrupted by user") {
			continue // Claude Code noting the user hit escape
		}
		out = append(out, msg{role: e.Type, text: text, at: e.Timestamp})
	}
	return out, sc.Err()
}

// contentText pulls the plain text out of a message's content, which
// is either a string or a list of blocks.
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// LastTurn returns the last user prompt in the transcript and all
// assistant text written after it.
func LastTurn(transcriptPath string) (user, assistant string, err error) {
	msgs, err := readTranscript(transcriptPath)
	if err != nil {
		return "", "", err
	}
	last := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].role == "user" {
			last = i
			break
		}
	}
	if last < 0 {
		return "", "", nil
	}
	var a []string
	for _, m := range msgs[last+1:] {
		a = append(a, m.text)
	}
	return msgs[last].text, strings.Join(a, "\n\n"), nil
}

// TimedTurn is one exchange of a transcript: a prompt, the last thing
// the agent said before the next one, and when the prompt was sent.
type TimedTurn struct {
	User, Assistant string
	At              time.Time
}

// TranscriptTurns splits a Claude Code transcript into turns the way the
// stop hook captures them: each prompt with the agent's final message.
func TranscriptTurns(transcriptPath string) ([]TimedTurn, error) {
	msgs, err := readTranscript(transcriptPath)
	if err != nil {
		return nil, err
	}
	var out []TimedTurn
	for _, m := range msgs {
		switch {
		case m.role == "user":
			out = append(out, TimedTurn{User: m.text, At: m.at})
		case len(out) > 0:
			out[len(out)-1].Assistant = m.text
		}
	}
	return out, nil
}

// Tail returns the last n messages as "role: text" lines, each capped,
// for archiving before a context compaction.
func Tail(transcriptPath string, n int) (string, error) {
	msgs, err := readTranscript(transcriptPath)
	if err != nil {
		return "", err
	}
	if len(msgs) > n {
		msgs = msgs[len(msgs)-n:]
	}
	var lines []string
	for _, m := range msgs {
		lines = append(lines, m.role+": "+truncate(m.text, 600))
	}
	return strings.Join(lines, "\n"), nil
}
