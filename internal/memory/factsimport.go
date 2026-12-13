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
// The rename happens before anything is added, so when several
// processes open the same root at once only the one whose rename
// succeeds imports. If it stops halfway, the facts are still in
// facts.db.imported.
func importFacts(root string, vs *vectorstore.Store) error {
	path := filepath.Join(root, "facts.db")
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	type fact struct{ text, source string }
	var facts []fact
	db, err := sql.Open("sqlite", sqliteutil.DSN(path))
	if err != nil {
		return fmt.Errorf("memory: open old facts: %w", err)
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
	if err := os.Rename(path, path+".imported"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // another process got there first
		}
		return fmt.Errorf("memory: set old facts aside: %w", err)
	}
	for _, f := range facts {
		if _, err := vs.Add(f.text, f.source, "fact"); err != nil {
			return fmt.Errorf("memory: import fact: %w", err)
		}
	}
	return nil
}
