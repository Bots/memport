package tenants

import (
	"archive/tar"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/Bots/memport/internal/accounts"
)

// snapshotName is how Snapshot names its folders; Prune only ever
// deletes folders matching it.
var snapshotName = regexp.MustCompile(`^memport-\d{8}-\d{6}$`)

// SnapshotReport says what a snapshot holds.
type SnapshotReport struct {
	Dir     string
	Tenants int
	Bytes   int64
}

// Snapshot copies a hosted data directory (accounts.db plus every
// tenant's facts.db, vectors.db, wiki/ and capture-paused flag) into
// a new folder under outParent, named memport-<UTC time>. Databases
// are copied with VACUUM INTO, so the copy is consistent while the
// server keeps running. The folder has the data directory's layout:
// restoring is copying it back. It appears only when complete.
func Snapshot(dataDir, outParent string, now time.Time) (SnapshotReport, error) {
	if err := os.MkdirAll(outParent, 0o700); err != nil {
		return SnapshotReport{}, err
	}
	name := "memport-" + now.UTC().Format("20060102-150405")
	final := filepath.Join(outParent, name)
	if _, err := os.Stat(final); err == nil {
		return SnapshotReport{}, fmt.Errorf("snapshot %s already exists", final)
	}
	tmp := final + ".partial"
	if err := os.RemoveAll(tmp); err != nil {
		return SnapshotReport{}, err
	}
	if err := os.MkdirAll(filepath.Join(tmp, "tenants"), 0o700); err != nil {
		return SnapshotReport{}, err
	}
	fail := func(err error) (SnapshotReport, error) {
		os.RemoveAll(tmp)
		return SnapshotReport{}, err
	}
	if err := vacuumInto(filepath.Join(dataDir, "accounts.db"), filepath.Join(tmp, "accounts.db")); err != nil {
		return fail(fmt.Errorf("accounts.db: %w", err))
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "tenants"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	rep := SnapshotReport{Dir: final}
	for _, e := range entries {
		if !e.IsDir() || !accounts.ValidTenantID(e.Name()) {
			continue
		}
		src := filepath.Join(dataDir, "tenants", e.Name())
		dst := filepath.Join(tmp, "tenants", e.Name())
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return fail(err)
		}
		for _, f := range []string{"facts.db", "vectors.db"} {
			if _, err := os.Stat(filepath.Join(src, f)); err != nil {
				continue
			}
			if err := vacuumInto(filepath.Join(src, f), filepath.Join(dst, f)); err != nil {
				return fail(fmt.Errorf("%s/%s: %w", e.Name(), f, err))
			}
		}
		if _, err := os.Stat(filepath.Join(src, "wiki")); err == nil {
			if err := copyTree(filepath.Join(src, "wiki"), filepath.Join(dst, "wiki")); err != nil {
				return fail(fmt.Errorf("%s/wiki: %w", e.Name(), err))
			}
		}
		if _, err := os.Stat(filepath.Join(src, "capture-paused")); err == nil {
			if err := os.WriteFile(filepath.Join(dst, "capture-paused"), nil, 0o600); err != nil {
				return fail(err)
			}
		}
		rep.Tenants++
	}
	if err := os.Rename(tmp, final); err != nil {
		return fail(err)
	}
	rep.Bytes, _ = dirSize(final)
	return rep, nil
}

// Prune deletes all but the newest keep snapshots in outParent, and
// any leftover .partial folders. It touches nothing else.
func Prune(outParent string, keep int) ([]string, error) {
	if keep < 1 {
		keep = 1
	}
	entries, err := os.ReadDir(outParent)
	if err != nil {
		return nil, err
	}
	var snaps, removed []string
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() {
			continue
		}
		if filepath.Ext(n) == ".partial" && snapshotName.MatchString(n[:len(n)-len(".partial")]) {
			if err := os.RemoveAll(filepath.Join(outParent, n)); err != nil {
				return removed, err
			}
			removed = append(removed, n)
			continue
		}
		if snapshotName.MatchString(n) {
			snaps = append(snaps, n)
		}
	}
	sort.Strings(snaps) // names sort by time
	for len(snaps) > keep {
		if err := os.RemoveAll(filepath.Join(outParent, snaps[0])); err != nil {
			return removed, err
		}
		removed = append(removed, snaps[0])
		snaps = snaps[1:]
	}
	return removed, nil
}

func vacuumInto(from, to string) error {
	db, err := sql.Open("sqlite", "file:"+from+"?mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.Ping(); err != nil {
		return err
	}
	_, err = db.Exec(`VACUUM INTO ?`, to)
	return err
}

func dirSize(dir string) (int64, error) {
	var n int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n, err
}

// Latest returns the newest complete snapshot folder in outParent.
func Latest(outParent string) (string, error) {
	entries, err := os.ReadDir(outParent)
	if err != nil {
		return "", err
	}
	var newest string
	for _, e := range entries {
		if e.IsDir() && snapshotName.MatchString(e.Name()) && e.Name() > newest {
			newest = e.Name()
		}
	}
	if newest == "" {
		return "", fmt.Errorf("no snapshots in %s", outParent)
	}
	return filepath.Join(outParent, newest), nil
}

// WriteTar streams a snapshot folder as a tar, paths relative to its
// parent (so it unpacks as memport-<time>/...). Regular files and
// folders only.
func WriteTar(w io.Writer, dir string) error {
	tw := tar.NewWriter(w)
	parent := filepath.Dir(dir)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(parent, path)
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if d.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}
