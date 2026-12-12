// Package structured implements the exact-lookup fact tier: a plain
// SQLite table of key/value facts, optionally grouped under an
// entity (a person, a project, "self"). This is the tier for things
// you'd look up by exact key rather than search semantically: a
// preference, a setting, someone's birthday, a project's repo URL.
//
// Portability: one .db file, pure Go (modernc.org/sqlite, no cgo).
// Copy it, git-track it, done -- no native library to rebuild on a
// new machine.
package structured

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Bots/memport/internal/sqliteutil"
)

type Fact struct {
	Entity  string
	Key     string
	Value   string
	Source  string
	Updated time.Time
}

const schema = `
CREATE TABLE IF NOT EXISTS facts (
    entity  TEXT NOT NULL,
    key     TEXT NOT NULL,
    value   TEXT NOT NULL,
    source  TEXT,
    updated REAL NOT NULL,
    PRIMARY KEY (entity, key)
);
CREATE INDEX IF NOT EXISTS idx_facts_entity ON facts(entity);
`

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("structured: mkdir: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteutil.DSN(path))
	if err != nil {
		return nil, fmt.Errorf("structured: open: %w", err)
	}
	if err := sqliteutil.ExecSchemaWithRetry(db, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("structured: schema: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Set(entity, key, value, source string) error {
	_, err := s.db.Exec(
		`INSERT INTO facts (entity, key, value, source, updated) VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(entity, key) DO UPDATE SET value=excluded.value, source=excluded.source, updated=excluded.updated`,
		entity, key, value, source, float64(time.Now().UnixNano())/1e9,
	)
	return err
}

func (s *Store) Get(entity, key string) (*Fact, error) {
	row := s.db.QueryRow(`SELECT entity, key, value, source, updated FROM facts WHERE entity=? AND key=?`, entity, key)
	return scanFact(row)
}

func (s *Store) EntityFacts(entity string) ([]Fact, error) {
	rows, err := s.db.Query(`SELECT entity, key, value, source, updated FROM facts WHERE entity=? ORDER BY key`, entity)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFacts(rows)
}

// SearchKeys does a substring match over entity/key/value -- not
// semantic, just a fallback for when the caller doesn't know the
// exact key.
func (s *Store) SearchKeys(term string) ([]Fact, error) {
	like := "%" + term + "%"
	rows, err := s.db.Query(
		`SELECT entity, key, value, source, updated FROM facts
		 WHERE entity LIKE ? OR key LIKE ? OR value LIKE ? ORDER BY updated DESC`,
		like, like, like,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFacts(rows)
}

func (s *Store) Delete(entity, key string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM facts WHERE entity=? AND key=?`, entity, key)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) AllEntities() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT entity FROM facts ORDER BY entity`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var e string
		if err := rows.Scan(&e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// AllFacts returns every fact across every entity, ordered for a
// stable listing (entity, then key). Used by callers (the web UI's
// facts browser) that want the whole table rather than one entity's
// slice via EntityFacts or an exact Get.
func (s *Store) AllFacts() ([]Fact, error) {
	rows, err := s.db.Query(`SELECT entity, key, value, source, updated FROM facts ORDER BY entity, key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanFacts(rows)
}

func (s *Store) Count() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM facts`).Scan(&n)
	return n, err
}

// BackupTo writes a consistent copy of the database to path.
func (s *Store) BackupTo(path string) error {
	_, err := s.db.Exec(`VACUUM INTO ?`, path)
	return err
}

// SetValue changes a fact's value but keeps its source.
func (s *Store) SetValue(entity, key, value string) error {
	_, err := s.db.Exec(`UPDATE facts SET value = ? WHERE entity = ? AND key = ?`, value, entity, key)
	return err
}

func (s *Store) Close() error { return s.db.Close() }

func scanFact(row *sql.Row) (*Fact, error) {
	var f Fact
	var updated float64
	err := row.Scan(&f.Entity, &f.Key, &f.Value, &f.Source, &updated)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.Updated = time.Unix(0, int64(updated*1e9))
	return &f, nil
}

func scanFacts(rows *sql.Rows) ([]Fact, error) {
	var out []Fact
	for rows.Next() {
		var f Fact
		var updated float64
		if err := rows.Scan(&f.Entity, &f.Key, &f.Value, &f.Source, &updated); err != nil {
			return nil, err
		}
		f.Updated = time.Unix(0, int64(updated*1e9))
		out = append(out, f)
	}
	return out, rows.Err()
}

// Normalize matches the Python prototype's key normalization so facts
// extracted by the router land on consistent keys ("favorite editor"
// and "Favorite Editor" both become "favorite_editor").
func Normalize(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.ReplaceAll(s, " ", "_")
}
