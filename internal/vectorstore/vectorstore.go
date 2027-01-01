// Package vectorstore implements the fuzzy semantic recall tier:
// chunks of text embedded via the pluggable embeddings.Embedder and
// stored in SQLite (vector as a float32 BLOB). Search is brute-force
// cosine similarity over everything in memory -- fine up to tens of
// thousands of chunks, which covers one person's memory with a lot
// of headroom. If that's ever not enough, swap in a real vector
// index behind this same Store interface.
package vectorstore

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"

	_ "modernc.org/sqlite"

	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/sqliteutil"
)

type Hit struct {
	ID     int64
	Text   string
	Source string
	Tags   string
	Score  float32
	// Lift is how far Score stands above this query's median score over
	// the whole store. Unrelated memories sit near the median whatever
	// the embedding model, so Lift says "relevant" more reliably than
	// Score, whose typical range differs from model to model.
	Lift float32
	// Gap is how far Score stands above the GapRank-th best score for
	// this query. Lift measures against the whole store; Gap against
	// the crowd of near matches. Unrelated memories score about the
	// same as that crowd, a real answer stands clear of it.
	Gap float32
	// Cover is the share of the question's keyword weight this memory
	// contains, 0 to 1, rare words weighing more (see bm25).
	Cover   float32
	Created time.Time
}

const schema = `
CREATE TABLE IF NOT EXISTS chunks (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    text    TEXT NOT NULL,
    source  TEXT NOT NULL,
    tags    TEXT NOT NULL DEFAULT '',
    created REAL NOT NULL,
    model   TEXT NOT NULL,
    dim     INTEGER NOT NULL,
    vector  BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_chunks_source ON chunks(source);
-- forgotten chunks wait here, restorable, until purged (TrashDays)
CREATE TABLE IF NOT EXISTS trash (
    id         INTEGER PRIMARY KEY,
    text       TEXT NOT NULL,
    source     TEXT NOT NULL,
    tags       TEXT NOT NULL DEFAULT '',
    created    REAL NOT NULL,
    model      TEXT NOT NULL,
    dim        INTEGER NOT NULL,
    vector     BLOB NOT NULL,
    deleted_at REAL NOT NULL,
    deleted_by TEXT NOT NULL DEFAULT ''
);
-- every forget, restore and purge, kept after the text is gone
CREATE TABLE IF NOT EXISTS forget_log (
    at       REAL NOT NULL,
    action   TEXT NOT NULL,
    chunk_id INTEGER NOT NULL,
    source   TEXT NOT NULL,
    preview  TEXT NOT NULL,
    by       TEXT NOT NULL DEFAULT ''
);
`

type Store struct {
	db       *sql.DB
	embedder embeddings.Embedder
}

func Open(path string, embedder embeddings.Embedder) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("vectorstore: mkdir: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteutil.DSN(path))
	if err != nil {
		return nil, fmt.Errorf("vectorstore: open: %w", err)
	}
	if err := sqliteutil.ExecSchemaWithRetry(db, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("vectorstore: schema: %w", err)
	}
	st := &Store{db: db, embedder: embedder}
	if _, err := st.PurgeTrash(time.Now()); err != nil {
		db.Close()
		return nil, fmt.Errorf("vectorstore: purge trash: %w", err)
	}
	return st, nil
}

func encodeVector(v []float32) []byte {
	buf := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

func decodeVector(b []byte) []float32 { return decodeVectorInto(nil, b) }

// decodeVectorInto is decodeVector reusing buf's space when it's big
// enough, for loops that look at one stored vector at a time.
func decodeVectorInto(buf []float32, b []byte) []float32 {
	n := len(b) / 4
	if cap(buf) < n {
		buf = make([]float32, n)
	}
	buf = buf[:n]
	for i := range buf {
		buf[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return buf
}

func (s *Store) Add(text, source, tags string) (int64, error) {
	ids, err := s.AddMany([]string{text}, source, tags)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return ids[0], nil
}

// DuplicateCosine: two memories this similar under a real embedding
// model say the same thing. On real data every pair at 0.97 or above
// was a copy (the same turn stored twice, re-sent text, a repeated
// paste), and the closest pair that wasn't scored 0.93. The hash
// fallback's scores don't mean that, so with it only exact copies count.
const DuplicateCosine = 0.97

// Dup is a stored memory that copies an older one.
type Dup struct {
	ID     int64
	Of     int64 // the older memory it copies, which is kept
	Source string
	Text   string
}

// realModel says whether near-duplicate detection can be trusted.
func (s *Store) realModel() bool {
	_, hashing := s.embedder.(*embeddings.HashEmbedder)
	return !hashing
}

type storedVec struct {
	id  int64
	src string
	txt string
	vec []float32
}

func (s *Store) currentVectors() ([]storedVec, error) {
	rows, err := s.db.Query(`SELECT id, source, text, vector FROM chunks WHERE model = ? ORDER BY id`, s.embedder.Name())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedVec
	for rows.Next() {
		var v storedVec
		var b []byte
		if err := rows.Scan(&v.id, &v.src, &v.txt, &b); err != nil {
			return nil, err
		}
		v.vec = decodeVector(b)
		out = append(out, v)
	}
	return out, rows.Err()
}

// copyOf returns a stored memory that text copies: one at least
// threshold similar whose words include every word of text. Similarity
// alone also matched an update: "the frontend builds on Node 22" scored
// above 0.97 against the same turn saying Node 18, and the newer answer
// was thrown away.
func copyOf(vec []float32, text string, among []storedVec, threshold float32) (int64, bool) {
	n := norm(vec)
	if n == 0 {
		return 0, false
	}
	var words map[string]bool
	for _, v := range among {
		if cosine(v.vec, vec, n) < threshold {
			continue
		}
		if words == nil {
			words = wordSet(text)
		}
		if coversWords(wordSet(v.txt), words) {
			return v.id, true
		}
	}
	return 0, false
}

// storedCopies finds, for each text, the oldest stored memory it copies
// (see copyOf), by index. It reads the store one memory at a time, so
// saving a turn doesn't need the whole store in memory.
func (s *Store) storedCopies(vecs [][]float32, texts []string, threshold float32) (map[int]int64, error) {
	rows, err := s.db.Query(`SELECT id, text, vector FROM chunks WHERE model = ? ORDER BY id`, s.embedder.Name())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	norms := make([]float32, len(vecs))
	for i, v := range vecs {
		norms[i] = norm(v)
	}
	words := make([]map[string]bool, len(texts))
	out := map[int]int64{}
	var vec []float32
	for rows.Next() {
		var id int64
		var text, b sql.RawBytes
		if err := rows.Scan(&id, &text, &b); err != nil {
			return nil, err
		}
		vec = decodeVectorInto(vec, b)
		for i := range vecs {
			if _, done := out[i]; done || norms[i] == 0 || cosine(vec, vecs[i], norms[i]) < threshold {
				continue
			}
			if words[i] == nil {
				words[i] = wordSet(texts[i])
			}
			if coversWords(wordSet(string(text)), words[i]) {
				out[i] = id
			}
		}
	}
	return out, rows.Err()
}

// wordSet is the lowercased words and numbers of s.
func wordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		out[w] = true
	}
	return out
}

// coversWords says whether have holds every word in want.
func coversWords(have, want map[string]bool) bool {
	for w := range want {
		if !have[w] {
			return false
		}
	}
	return true
}

// NearDuplicates lists memories that copy an older one (threshold is a
// cosine, see DuplicateCosine). Each is reported once, against the
// oldest memory it copies. With the hash fallback, nothing: its scores
// can't tell a copy from a close paraphrase.
func (s *Store) NearDuplicates(threshold float32) ([]Dup, error) {
	if !s.realModel() {
		return nil, nil
	}
	all, err := s.currentVectors()
	if err != nil {
		return nil, err
	}
	var out []Dup
	var kept []storedVec
	for _, v := range all { // oldest first
		if id, ok := copyOf(v.vec, v.txt, kept, threshold); ok {
			out = append(out, Dup{ID: v.id, Of: id, Source: v.src, Text: v.txt})
			continue
		}
		kept = append(kept, v)
	}
	return out, nil
}

// AddManyNew is AddMany, skipping texts that copy a memory already
// stored (or one earlier in texts): reported in skipped by index, with
// the id they copy. Real embedding models only; with the hash fallback
// every text is added.
func (s *Store) AddManyNew(texts []string, source, tags string) (ids []int64, skipped map[int]int64, err error) {
	if len(texts) == 0 {
		return nil, nil, nil
	}
	vecs, err := s.embedder.Embed(texts)
	if err != nil {
		return nil, nil, fmt.Errorf("vectorstore: embed: %w", err)
	}
	var copies map[int]int64
	if s.realModel() {
		if copies, err = s.storedCopies(vecs, texts, DuplicateCosine); err != nil {
			return nil, nil, err
		}
	}
	var added []storedVec // earlier texts of this call
	skipped = map[int]int64{}
	now := float64(time.Now().UnixNano()) / 1e9
	for i, text := range texts {
		if s.realModel() {
			id, ok := copies[i]
			if !ok {
				id, ok = copyOf(vecs[i], text, added, DuplicateCosine)
			}
			if ok {
				skipped[i] = id
				continue
			}
		}
		res, err := s.db.Exec(
			`INSERT INTO chunks (text, source, tags, created, model, dim, vector) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			text, source, tags, now, s.embedder.Name(), s.embedder.Dim(), encodeVector(vecs[i]),
		)
		if err != nil {
			return ids, skipped, err
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
		added = append(added, storedVec{id: id, src: source, txt: text, vec: vecs[i]})
	}
	return ids, skipped, nil
}

// Dated is a memory carried over from another store, keeping its source
// and the time it was first saved.
type Dated struct {
	Text, Source string
	Created      float64 // unix seconds
}

// AddDated stores memories with their original source and date.
func (s *Store) AddDated(items []Dated) ([]int64, error) {
	if len(items) == 0 {
		return nil, nil
	}
	texts := make([]string, len(items))
	for i, it := range items {
		texts[i] = it.Text
	}
	vecs, err := s.embedder.Embed(texts)
	if err != nil {
		return nil, fmt.Errorf("vectorstore: embed: %w", err)
	}
	ids := make([]int64, 0, len(items))
	for i, it := range items {
		res, err := s.db.Exec(
			`INSERT INTO chunks (text, source, tags, created, model, dim, vector) VALUES (?, ?, '', ?, ?, ?, ?)`,
			it.Text, it.Source, it.Created, s.embedder.Name(), s.embedder.Dim(), encodeVector(vecs[i]),
		)
		if err != nil {
			return nil, err
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}
	return ids, nil
}

func (s *Store) AddMany(texts []string, source, tags string) ([]int64, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	vecs, err := s.embedder.Embed(texts)
	if err != nil {
		return nil, fmt.Errorf("vectorstore: embed: %w", err)
	}
	now := float64(time.Now().UnixNano()) / 1e9
	ids := make([]int64, 0, len(texts))
	for i, text := range texts {
		res, err := s.db.Exec(
			`INSERT INTO chunks (text, source, tags, created, model, dim, vector) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			text, source, tags, now, s.embedder.Name(), s.embedder.Dim(), encodeVector(vecs[i]),
		)
		if err != nil {
			return nil, err
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}
	return ids, nil
}

type row struct {
	id      int64
	text    string
	source  string
	tags    string
	created float64
	score   float32
}

// Search ranks chunks by cosine similarity to query. Normally only
// chunks embedded by the current model are compared. With the hash
// fallback (Ollama down, say), every chunk is compared: hashing is cheap,
// so chunks saved under another model are hashed on the spot and a
// memory never vanishes just because Ollama isn't running.
func (s *Store) Search(query string, topK int, sourceFilter string) ([]Hit, error) {
	model := s.embedder.Name()
	_, hashing := s.embedder.(*embeddings.HashEmbedder)
	q := `SELECT id, text, source, tags, created, model, vector FROM chunks WHERE (model = ? OR ?)`
	args := []any{model, hashing}
	if sourceFilter != "" {
		q += ` AND source = ?`
		args = append(args, sourceFilter)
	}
	var any int
	if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM chunks)`).Scan(&any); err != nil {
		return nil, err
	}
	if any == 0 {
		return nil, nil
	}
	qvecs, err := s.embedder.Embed([]string{query})
	if err != nil {
		return nil, fmt.Errorf("vectorstore: embed query: %w", err)
	}
	qvec := qvecs[0]
	qnorm := norm(qvec)
	if qnorm == 0 {
		qnorm = 1
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// Each vector is scored as it's read and then dropped: they are most
	// of a store's size, and keeping them all meant one search needed
	// more memory than the store takes on disk.
	var vec []float32
	var all []row
	var rehash []int // rows saved under another model, hashed below
	for rows.Next() {
		var r row
		var rowModel string
		var vecBytes sql.RawBytes
		if err := rows.Scan(&r.id, &r.text, &r.source, &r.tags, &r.created, &rowModel, &vecBytes); err != nil {
			return nil, err
		}
		if rowModel == model {
			vec = decodeVectorInto(vec, vecBytes)
			r.score = cosine(vec, qvec, qnorm)
		} else {
			rehash = append(rehash, len(all))
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(rehash) > 0 {
		texts := make([]string, len(rehash))
		for i, j := range rehash {
			texts[i] = all[j].text
		}
		vecs, err := s.embedder.Embed(texts)
		if err != nil {
			return nil, fmt.Errorf("vectorstore: embed: %w", err)
		}
		for i, j := range rehash {
			all[j].score = cosine(vecs[i], qvec, qnorm)
		}
	}
	if len(all) == 0 {
		return nil, nil
	}

	hits := make([]Hit, len(all))
	texts := make([]string, len(all))
	for i, r := range all {
		hits[i] = Hit{
			ID: r.id, Text: r.text, Source: r.source, Tags: r.tags,
			Score: r.score, Created: time.Unix(0, int64(r.created*1e9)),
		}
		texts[i] = r.text
	}
	// With the hash fallback, rank by keywords (BM25) and report the
	// share of the question's keyword weight a memory covers: hashed
	// word counts rank badly and their cosine means little. Real
	// embeddings keep cosine; on the recall eval, mixing keywords in
	// only made them worse.
	key := make([]float64, len(hits))
	if hashing {
		lex, cover := bm25(query, texts)
		for i := range hits {
			key[i] = lex[i] + 1e-3*float64(hits[i].Score)
			hits[i].Score = float32(cover[i])
			hits[i].Cover = float32(cover[i])
		}
	} else {
		cover := coverage(query, texts)
		for i := range hits {
			hits[i].Cover = float32(cover[i])
			key[i] = float64(hits[i].Score)
		}
	}
	// A captured turn often repeats the question word for word without
	// answering it ("how big is X?" "No idea."), so it can outrank the
	// note that does answer it. Captures count a little less than
	// memories someone chose to save.
	for i := range hits {
		if Captured(hits[i].Source) {
			hits[i].Score *= CapturedWeight
			key[i] *= CapturedWeight
		}
	}
	scores := make([]float64, len(hits))
	for i := range hits {
		scores[i] = float64(hits[i].Score)
	}
	sort.Float64s(scores)
	// with few memories the median says nothing; Lift is then Score
	median, crowd := float32(0), float32(0)
	if len(scores) >= minForLift {
		median = float32(scores[len(scores)/2])
	}
	if c, ok := crowdScore(hits); ok {
		crowd = c
	}
	for i := range hits {
		hits[i].Lift = hits[i].Score - median
		hits[i].Gap = hits[i].Score - crowd
	}
	order := make([]int, len(hits))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return key[order[a]] > key[order[b]] })
	sorted := make([]Hit, len(hits))
	for i, j := range order {
		sorted[i] = hits[j]
	}
	hits = sorted
	if topK > 0 && topK < len(hits) {
		hits = hits[:topK]
	}
	return hits, nil
}

func norm(v []float32) float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	return float32(math.Sqrt(sum))
}

func cosine(a, b []float32, bNorm float32) float32 {
	aNorm := norm(a)
	if aNorm == 0 {
		return 0
	}
	var dot float64
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		dot += float64(a[i]) * float64(b[i])
	}
	return float32(dot) / (aNorm * bNorm)
}

// DeleteSource moves every chunk stored under source to the trash.
func (s *Store) DeleteSource(source string) (int64, error) {
	return s.trashWhere(`source = ?`, []any{source}, "")
}

// DeleteSourceBy is DeleteSource, noting who asked (for the log).
func (s *Store) DeleteSourceBy(source, by string) (int64, error) {
	return s.trashWhere(`source = ?`, []any{source}, by)
}

// Delete moves one chunk to the trash. Reports whether it existed.
func (s *Store) Delete(id int64) (bool, error) { return s.DeleteBy(id, "") }

// DeleteBy is Delete, noting who asked (for the log).
func (s *Store) DeleteBy(id int64, by string) (bool, error) {
	n, err := s.trashWhere(`id = ?`, []any{id}, by)
	return n > 0, err
}

// TrashDays is how long a forgotten memory can be restored.
const TrashDays = 7

// previewLen: how much of a forgotten memory the log keeps, enough to
// tell what it was after the text itself is purged.
const previewLen = 80

func (s *Store) trashWhere(where string, args []any, by string) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := float64(time.Now().UnixNano()) / 1e9
	if _, err := tx.Exec(`INSERT INTO forget_log (at, action, chunk_id, source, preview, by)
		SELECT ?, 'forgot', id, source, substr(text, 1, ?), ? FROM chunks WHERE `+where,
		append([]any{now, previewLen, by}, args...)...); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO trash (id, text, source, tags, created, model, dim, vector, deleted_at, deleted_by)
		SELECT id, text, source, tags, created, model, dim, vector, ?, ? FROM chunks WHERE `+where,
		append([]any{now, by}, args...)...); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM chunks WHERE `+where, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, tx.Commit()
}

// Trashed is a forgotten memory still in the trash.
type Trashed struct {
	ID        int64
	Text      string
	Source    string
	Created   time.Time
	DeletedAt time.Time
	DeletedBy string
}

// Trash lists the trash, most recently forgotten first.
func (s *Store) Trash() ([]Trashed, error) {
	rows, err := s.db.Query(`SELECT id, text, source, created, deleted_at, deleted_by FROM trash ORDER BY deleted_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Trashed
	for rows.Next() {
		var t Trashed
		var created, at float64
		if err := rows.Scan(&t.ID, &t.Text, &t.Source, &created, &at, &t.DeletedBy); err != nil {
			return nil, err
		}
		t.Created = time.Unix(0, int64(created*1e9))
		t.DeletedAt = time.Unix(0, int64(at*1e9))
		out = append(out, t)
	}
	return out, rows.Err()
}

// Restore moves a chunk back from the trash, with its old id. Reports
// whether it was in the trash.
func (s *Store) Restore(id int64, by string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO chunks (id, text, source, tags, created, model, dim, vector)
		SELECT id, text, source, tags, created, model, dim, vector FROM trash WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	now := float64(time.Now().UnixNano()) / 1e9
	if _, err := tx.Exec(`INSERT INTO forget_log (at, action, chunk_id, source, preview, by)
		SELECT ?, 'restored', id, source, substr(text, 1, ?), ? FROM trash WHERE id = ?`, now, previewLen, by, id); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM trash WHERE id = ?`, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// PurgeTrash deletes for good what was forgotten more than TrashDays
// before now. The log keeps a line for each.
func (s *Store) PurgeTrash(now time.Time) (int64, error) {
	cutoff := float64(now.Add(-TrashDays*24*time.Hour).UnixNano()) / 1e9
	at := float64(now.UnixNano()) / 1e9
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO forget_log (at, action, chunk_id, source, preview, by)
		SELECT ?, 'purged', id, source, substr(text, 1, ?), '' FROM trash WHERE deleted_at < ?`, at, previewLen, cutoff); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`DELETE FROM trash WHERE deleted_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, tx.Commit()
}

// LogEntry is one line of the forget log.
type LogEntry struct {
	At      time.Time
	Action  string // forgot, restored, purged
	ChunkID int64
	Source  string
	Preview string
	By      string
}

// ForgetLog returns the newest log lines first.
func (s *Store) ForgetLog(limit int) ([]LogEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT at, action, chunk_id, source, preview, by FROM forget_log ORDER BY at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogEntry
	for rows.Next() {
		var e LogEntry
		var at float64
		if err := rows.Scan(&at, &e.Action, &e.ChunkID, &e.Source, &e.Preview, &e.By); err != nil {
			return nil, err
		}
		e.At = time.Unix(0, int64(at*1e9))
		out = append(out, e)
	}
	return out, rows.Err()
}

// Recent lists the newest chunks, across every embedding model (a
// chunk from another model still holds text worth seeing and
// deleting). sourcePrefix filters by source, e.g. "hook:" for
// everything captured by agent hooks. Score is always 0.
func (s *Store) Recent(limit int, sourcePrefix string) ([]Hit, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT id, text, source, tags, created FROM chunks`
	var args []any
	if sourcePrefix != "" {
		q += ` WHERE substr(source, 1, ?) = ?`
		args = append(args, len(sourcePrefix), sourcePrefix)
	}
	q += ` ORDER BY created DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Hit
	for rows.Next() {
		var h Hit
		var created float64
		if err := rows.Scan(&h.ID, &h.Text, &h.Source, &h.Tags, &created); err != nil {
			return nil, err
		}
		h.Created = time.Unix(0, int64(created*1e9))
		out = append(out, h)
	}
	return out, rows.Err()
}

// Chunk is one stored row, whatever model embedded it.
type Chunk struct {
	ID     int64
	Text   string
	Source string
	Model  string
}

// All returns every chunk (text only, no vectors), oldest first.
func (s *Store) All() ([]Chunk, error) {
	rows, err := s.db.Query(`SELECT id, text, source, model FROM chunks ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Chunk
	for rows.Next() {
		var c Chunk
		if err := rows.Scan(&c.ID, &c.Text, &c.Source, &c.Model); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Rewrite replaces a chunk's text and re-embeds it with the current
// embedder (the old vector was computed from the old text).
func (s *Store) Rewrite(id int64, text string) error {
	vecs, err := s.embedder.Embed([]string{text})
	if err != nil {
		return fmt.Errorf("vectorstore: embed: %w", err)
	}
	_, err = s.db.Exec(`UPDATE chunks SET text = ?, model = ?, dim = ?, vector = ? WHERE id = ?`,
		text, s.embedder.Name(), s.embedder.Dim(), encodeVector(vecs[0]), id)
	return err
}

// BackupTo writes a consistent copy of the database to path.
func (s *Store) BackupTo(path string) error {
	_, err := s.db.Exec(`VACUUM INTO ?`, path)
	return err
}

func (s *Store) Count() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM chunks WHERE model = ?`, s.embedder.Name()).Scan(&n)
	return n, err
}

// StaleModelCount returns chunks embedded under a different model
// than the one currently active. Search quietly excludes these
// (comparing vectors across models is meaningless), but they aren't
// lost -- they become searchable again the moment the original
// embedder (e.g. Ollama) is available again. Surfaced via Stats so
// this is visible instead of a silent gap.
func (s *Store) StaleModelCount() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM chunks WHERE model != ?`, s.embedder.Name()).Scan(&n)
	return n, err
}

func (s *Store) Sources() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT source FROM chunks WHERE model = ? ORDER BY source`, s.embedder.Name())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var src string
		if err := rows.Scan(&src); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

func (s *Store) Close() error { return s.db.Close() }

// HasText reports whether a chunk with exactly this text is stored,
// under any model or source.
func (s *Store) HasText(text string) (bool, error) {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM chunks WHERE text = ? LIMIT 1`, text).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// NewerWins is how close two matches' scores must be for the newer one
// to go first, and SameTopic how similar their stored vectors must be.
// Chat logs keep every version of an answer, and the old one often
// scores the same as the current one: "which token do the hooks use"
// ranked the day-old "full token" turn (0.602) above the current
// "capture token" one (0.596); the two are 0.78 alike, while
// neighbouring turns on other parts of the setup were 0.69.
//
// SameQuestionWins is the wider margin for two turns that answer the
// same question word for word: asking it again is the clearest sign the
// later answer replaces the earlier one ("Jenkins is gone now: the api
// deploys from GitHub Actions" scored 0.010 under the Jenkins answer it
// replaced). That check needs no embedding model, so it works on the
// hash fallback too.
const (
	NewerWins        = 0.01
	SameTopic        = 0.75
	SameQuestionWins = 0.03
)

// PreferNewer reorders hits, sorted by score, so that of two captured
// turns the newer comes first when it is at least an hour newer (pieces
// of one turn keep their order) and either answers the same question
// within SameQuestionWins, or is on the same topic (SameTopic, real
// embedding model only) within NewerWins.
// Notes saved on purpose are never reordered by date: fresh chatter
// mustn't push down an older fact just for being newer.
func (s *Store) PreferNewer(hits []Hit) {
	if len(hits) < 2 {
		return
	}
	real := s.realModel()
	vecs := map[int64][]float32{}
	vec := func(id int64) []float32 {
		if v, ok := vecs[id]; ok {
			return v
		}
		var b []byte
		if s.db.QueryRow(`SELECT vector FROM chunks WHERE id = ? AND model = ?`, id, s.embedder.Name()).Scan(&b) != nil {
			vecs[id] = nil
			return nil
		}
		vecs[id] = decodeVector(b)
		return vecs[id]
	}
	newer := func(a, b Hit) bool { // should b go before a
		gap := a.Score - b.Score
		if gap >= SameQuestionWins || b.Created.Sub(a.Created) <= time.Hour || !Captured(a.Source) || !Captured(b.Source) {
			return false
		}
		if sameQuestion(a.Text, b.Text) {
			return true
		}
		if gap >= NewerWins || !real {
			return false
		}
		va, vb := vec(a.ID), vec(b.ID)
		return va != nil && vb != nil && len(va) == len(vb) && cosine(va, vb, norm(vb)) >= SameTopic
	}
	for pass := 0; pass < len(hits); pass++ {
		swapped := false
		for i := 0; i+1 < len(hits); i++ {
			if newer(hits[i], hits[i+1]) {
				hits[i], hits[i+1] = hits[i+1], hits[i]
				swapped = true
			}
		}
		if !swapped {
			return
		}
	}
}

// sameQuestion says whether two captured turns answer the same
// question: the same words in their "User: " lines, ignoring case and
// punctuation, and at least three of them ("ok" asked twice is not a
// topic).
func sameQuestion(a, b string) bool {
	qa, qb := turnQuestion(a), turnQuestion(b)
	if qa == "" || qb == "" {
		return false
	}
	wa, wb := wordSet(qa), wordSet(qb)
	return len(wa) >= 3 && len(wa) == len(wb) && coversWords(wa, wb)
}

// turnQuestion is the question of a "User: …\n\nAssistant: …" turn.
func turnQuestion(text string) string {
	q, ok := strings.CutPrefix(text, "User: ")
	if !ok {
		return ""
	}
	q, _, ok = strings.Cut(q, "\n\nAssistant:")
	if !ok {
		return ""
	}
	return q
}

// TurnQuestion finds the question a piece of a captured turn answers:
// the "User: ..." line of the first piece stored with it (same source,
// same moment, lower id). Pieces stored before every piece repeated its
// question are recalled alone otherwise. ok is false when hit is the
// first piece itself or nothing matches.
func (s *Store) TurnQuestion(h Hit) (string, bool) {
	if strings.HasPrefix(h.Text, "User: ") {
		return "", false
	}
	created := float64(h.Created.UnixNano()) / 1e9
	var text string
	err := s.db.QueryRow(`SELECT text FROM chunks WHERE source = ? AND id < ? AND abs(created - ?) < 0.001
		AND text LIKE 'User: %' ORDER BY id LIMIT 1`, h.Source, h.ID, created).Scan(&text)
	if err != nil {
		return "", false
	}
	q, _, found := strings.Cut(strings.TrimPrefix(text, "User: "), "\n\nAssistant: ")
	if !found {
		return "", false
	}
	return strings.TrimSpace(q), true
}

// ReembedStale recomputes the vectors of chunks stored under another
// embedding model, so they can be found again. Text, source, tags and
// dates are untouched. It works in batches, each committed on its own,
// so an interrupted run keeps what it finished and a rerun continues.
func (s *Store) ReembedStale(batch int) (int, error) {
	if batch <= 0 {
		batch = 32
	}
	done := 0
	for {
		n, err := s.ReembedSomeStale(batch)
		done += n
		if err != nil || n == 0 {
			return done, err
		}
	}
}

// ReembedSomeStale re-embeds at most n chunks stored under another
// model, in one transaction, and reports how many it did (0: none left).
func (s *Store) ReembedSomeStale(n int) (int, error) {
	model := s.embedder.Name()
	rows, err := s.db.Query(`SELECT id, text FROM chunks WHERE model != ? ORDER BY id LIMIT ?`, model, n)
	if err != nil {
		return 0, err
	}
	var ids []int64
	var texts []string
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
		texts = append(texts, text)
	}
	rows.Close()
	if len(ids) == 0 {
		return 0, nil
	}
	vecs, err := s.embedder.Embed(texts)
	if err != nil {
		return 0, fmt.Errorf("vectorstore: embed: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	for i, id := range ids {
		if _, err := tx.Exec(`UPDATE chunks SET model = ?, dim = ?, vector = ? WHERE id = ?`,
			model, s.embedder.Dim(), encodeVector(vecs[i]), id); err != nil {
			tx.Rollback()
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(ids), nil
}

// CapturedWeight scales the score of automatically captured turns, so
// a deliberate memory that matches about as well ranks above them.
// Small on purpose: with real embeddings a capture that matches much
// better should still win.
const CapturedWeight = 0.9

// FactPrefix starts the source of a fact memport distill drew from
// captured turns: "facts:" plus the turns' own source.
const FactPrefix = "facts:"

// ImportedChatPrefixes are the sources of chats imported from other
// assistants' exports (memport import): raw conversation, like a
// capture.
var ImportedChatPrefixes = []string{"chatgpt:", "claude-ai:", "gemini:"}

// Captured says whether source is raw conversation (agent hooks, the
// Hermes plugin, imported chats) rather than something saved on purpose
// (CLI, web, an agent's memport_remember, imported saved memories).
func Captured(source string) bool {
	if strings.HasPrefix(source, "hook:") || strings.HasPrefix(source, "hermes:") {
		return true
	}
	for _, p := range ImportedChatPrefixes {
		if strings.HasPrefix(source, p) {
			return true
		}
	}
	return false
}

// minForLift: below this many memories, Lift is just Score.
const minForLift = 20

// crowdScore is the GapRank-th best score counting each turn once: a
// long turn stored in pieces would otherwise fill the crowd with copies
// of its own topic and hide itself. ok is false in a store too small
// for a crowd.
func crowdScore(hits []Hit) (float32, bool) {
	type turn struct {
		source  string
		created int64
	}
	best := map[turn]float32{}
	for _, h := range hits {
		k := turn{h.Source, h.Created.UnixMilli()}
		if s, ok := best[k]; !ok || h.Score > s {
			best[k] = h.Score
		}
	}
	if len(best) < minForGap {
		return 0, false
	}
	scores := make([]float64, 0, len(best))
	for _, s := range best {
		scores = append(scores, float64(s))
	}
	sort.Float64s(scores)
	return float32(scores[len(scores)-GapRank]), true
}

// GapRank is the rank whose score Gap is measured from, and minForGap
// the number of turns below which Gap is just Score (the crowd is then
// most of the store).
const (
	GapRank   = 20
	minForGap = 4 * GapRank
)

// Relevant says whether h is worth putting in front of an agent
// unasked: it clears minScore, stands at least MinLift above the
// store's typical match for this query and MinGap above its crowd of
// near matches, and is within NearTop of the best hit. A memory sharing
// few of the question's words (Cover below MinCover) must stand
// ClearGap above the crowd instead: that is where "same topic, doesn't
// answer it" mostly sits. Tuned on internal/memory's recall_eval and
// recall_heldout questions together; recall_final is only for checking.
// Stricter values keep cutting junk but lose right answers with it.
func (h Hit) Relevant(top, minScore float32) bool {
	if h.Score < minScore || h.Lift < MinLift || h.Score < top-NearTop {
		return false
	}
	return h.Gap >= ClearGap || h.Gap >= MinGap && h.Cover >= MinCover
}

const (
	MinLift  = 0.15
	MinGap   = 0.07
	ClearGap = 0.15
	MinCover = 0.25
	NearTop  = 0.02
)
