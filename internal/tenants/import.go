package tenants

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// ImportRoot copies an existing single-user memport root (facts.db,
// vectors.db, wiki/) into a tenant directory. It copies rather than
// moves, using SQLite's VACUUM INTO for a consistent snapshot even if
// WAL files are lying around, and never touches the source. It
// refuses to write into a tenant that already has data.
func (p *Pool) ImportRoot(src, tenantID string) error {
	dst, err := p.Root(tenantID)
	if err != nil {
		return err
	}
	for _, f := range []string{"facts.db", "vectors.db"} {
		if _, err := os.Stat(filepath.Join(dst, f)); err == nil {
			return fmt.Errorf("tenants: %s already has %s; refusing to overwrite", tenantID, f)
		}
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	found := false
	for _, f := range []string{"facts.db", "vectors.db"} {
		from := filepath.Join(src, f)
		if _, err := os.Stat(from); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return err
		}
		found = true
		db, err := sql.Open("sqlite", "file:"+from+"?mode=ro")
		if err != nil {
			return err
		}
		_, err = db.Exec(`VACUUM INTO ?`, filepath.Join(dst, f))
		db.Close()
		if err != nil {
			return fmt.Errorf("tenants: copy %s: %w", f, err)
		}
	}
	if !found {
		return fmt.Errorf("tenants: no facts.db or vectors.db in %s", src)
	}
	wikiSrc := filepath.Join(src, "wiki")
	if _, err := os.Stat(wikiSrc); err == nil {
		if err := copyTree(wikiSrc, filepath.Join(dst, "wiki")); err != nil {
			return fmt.Errorf("tenants: copy wiki: %w", err)
		}
	}
	p.Touched(tenantID)
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.Type()&fs.ModeSymlink != 0 {
			return nil // never follow links out of the tree
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}
