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
	Lift    float32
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
	return &Store{db: db, embedder: embedder}, nil
}

func encodeVector(v []float32) []byte {
	buf := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

func decodeVector(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return v
}

func (s *Store) Add(text, source, tags string) (int64, error) {
	ids, err := s.AddMany([]string{text}, source, tags)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	return ids[0], nil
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
	vector  []float32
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
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var all []row
	var rehash []int // rows saved under another model, hashed below
	for rows.Next() {
		var r row
		var rowModel string
		var vecBytes []byte
		if err := rows.Scan(&r.id, &r.text, &r.source, &r.tags, &r.created, &rowModel, &vecBytes); err != nil {
			return nil, err
		}
		if rowModel == model {
			r.vector = decodeVector(vecBytes)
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
			all[j].vector = vecs[i]
		}
	}
	if len(all) == 0 {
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

	hits := make([]Hit, len(all))
	texts := make([]string, len(all))
	for i, r := range all {
		score := cosine(r.vector, qvec, qnorm)
		hits[i] = Hit{
			ID: r.id, Text: r.text, Source: r.source, Tags: r.tags,
			Score: score, Created: time.Unix(0, int64(r.created*1e9)),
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
		}
	} else {
		for i := range hits {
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
	median := float32(0)
	if len(scores) >= minForLift {
		median = float32(scores[len(scores)/2])
	}
	for i := range hits {
		hits[i].Lift = hits[i].Score - median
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

func (s *Store) DeleteSource(source string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM chunks WHERE source = ?`, source)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// Delete removes one chunk by id. Reports whether it existed.
func (s *Store) Delete(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM chunks WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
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

// Captured says whether source is an automatic capture (agent hooks,
// the Hermes plugin) rather than something saved on purpose (CLI, web,
// an agent's memport_remember).
func Captured(source string) bool {
	return strings.HasPrefix(source, "hook:") || strings.HasPrefix(source, "hermes:")
}

// minForLift: below this many memories, Lift is just Score.
const minForLift = 20

// Relevant says whether h is worth putting in front of an agent
// unasked: it clears minScore, stands at least MinLift above the
// store's typical match for this query, and is within NearTop of the
// best hit. Tuned on internal/memory's recall eval (TestRecallEval):
// with Ollama it cut unrelated memories injected per prompt from about
// 3 to 0.3 while still injecting the right one 98% of the time.
func (h Hit) Relevant(top, minScore float32) bool {
	return h.Score >= minScore && h.Lift >= MinLift && h.Score >= top-NearTop
}

const (
	MinLift = 0.15
	NearTop = 0.05
)
