// Package sqliteutil holds tiny helpers shared by the structured and
// vector SQLite stores. Not meant to grow into a general database
// layer -- just the two or three things both stores need.
package sqliteutil

import (
	"database/sql"
	"strings"
	"time"
)

// DSN appends the pragmas every memport SQLite connection wants:
// a busy_timeout so concurrent writers block-and-retry instead of
// failing immediately, and WAL mode so readers don't block writers.
func DSN(path string) string {
	return path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
}

// ExecSchemaWithRetry runs a schema-creation statement with its own
// short retry loop. Needed specifically for the cold-start case:
// several processes opening a brand-new database file in the same
// instant can race on the very first CREATE TABLE / WAL setup before
// a connection's busy_timeout pragma is reliably in effect, which
// busy_timeout alone does not fully cover.
func ExecSchemaWithRetry(db *sql.DB, schema string) error {
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		_, err := db.Exec(schema)
		if err == nil {
			return nil
		}
		lastErr = err
		if !strings.Contains(err.Error(), "locked") && !strings.Contains(err.Error(), "busy") {
			return err
		}
		time.Sleep(time.Duration(25*(attempt+1)) * time.Millisecond)
	}
	return lastErr
}
