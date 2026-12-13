package memory

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"

	"github.com/Bots/memport/internal/sqliteutil"
	"github.com/Bots/memport/internal/vectorstore"
)

// importFacts folds a facts.db left by older versions (which kept
// "my X is Y" facts in their own table) into vector memory, once:
// each fact becomes a short memory under its original source, and the
// file is renamed facts.db.imported (kept, never deleted).
//
// The file is set aside before anything is added, so when several
// processes open the same root at once only one imports. If it stops
// halfway, the facts are still in facts.db.imported. A facts.db that
// isn't an old memport store (empty, or no facts table) is left alone,
// and an earlier facts.db.imported is never overwritten.
func importFacts(root string, vs *vectorstore.Store) error {
	path := filepath.Join(root, "facts.db")
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		return nil
	}
	type fact struct{ text, source string }
	var facts []fact
	db, err := sql.Open("sqlite", sqliteutil.DSN(path))
	if err != nil {
		return fmt.Errorf("memory: open old facts: %w", err)
	}
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'facts'`).Scan(&tables); err != nil || tables == 0 {
		db.Close()
		return nil // not an old memport store: nothing to import
	}
	rows, err := db.Query(`SELECT entity, key, value, COALESCE(source, '') FROM facts ORDER BY updated`)
	if err == nil {
		for rows.Next() {
			var entity, key, value, source string
			if err = rows.Scan(&entity, &key, &value, &source); err != nil {
				break
			}
			if source == "" {
				source = "facts-import"
			}
			subject := "my"
			if entity != "self" {
				subject = entity + "'s"
			}
			facts = append(facts, fact{fmt.Sprintf("%s %s is %s", subject, key, value), source})
		}
		rows.Close()
	}
	db.Close() // checkpoints the WAL into facts.db before the rename
	if err != nil {
		return fmt.Errorf("memory: read old facts: %w", err)
	}
	aside, err := setAside(path)
	if err != nil || aside == "" {
		return err
	}
	for _, f := range facts {
		if _, err := vs.Add(f.text, f.source, "fact"); err != nil {
			return fmt.Errorf("memory: import fact: %w", err)
		}
	}
	return nil
}

// setAside moves path to path.imported (or .imported.2, .3, ...),
// never replacing an existing file. It links first and then removes
// the original, so if two processes race, the one whose remove fails
// takes its link back and reports "" (nothing to import).
func setAside(path string) (string, error) {
	for i := 1; i < 100; i++ {
		target := path + ".imported"
		if i > 1 {
			target = fmt.Sprintf("%s.imported.%d", path, i)
		}
		if err := os.Link(path, target); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			if errors.Is(err, os.ErrNotExist) {
				return "", nil // another process got there first
			}
			return "", fmt.Errorf("memory: set old facts aside: %w", err)
		}
		if err := os.Remove(path); err != nil {
			os.Remove(target)
			if errors.Is(err, os.ErrNotExist) {
				return "", nil
			}
			return "", fmt.Errorf("memory: set old facts aside: %w", err)
		}
		return target, nil
	}
	return "", errors.New("memory: set old facts aside: too many facts.db.imported files")
}
