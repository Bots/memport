package tenants

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bots/memport/internal/accounts"
)

func TestSnapshotRestoresWhileOpen(t *testing.T) {
	data := t.TempDir()
	acc, err := accounts.Open(filepath.Join(data, "accounts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer acc.Close()
	u, err := acc.CreateUser("a@example.com", false, "")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := NewPool(filepath.Join(data, "tenants"), 4, opener)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	mem, release, err := pool.Acquire(u.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mem.Remember("the backup canary is a yellow submarine parked in helsinki harbour", "self", "t"); err != nil {
		t.Fatal(err)
	}
	if err := mem.SetCapturePaused(true); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(data, "tenants", "not-a-tenant"), []byte("x"), 0o600)

	out := t.TempDir()
	// taken while the memory is open and in use
	rep, err := Snapshot(data, out, time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC))
	release()
	if err != nil {
		t.Fatal(err)
	}
	if rep.Tenants != 1 || filepath.Base(rep.Dir) != "memport-20261212-030000" || rep.Bytes == 0 {
		t.Fatalf("report %+v", rep)
	}

	// restore: the snapshot folder is a data directory
	acc2, err := accounts.Open(filepath.Join(rep.Dir, "accounts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer acc2.Close()
	if got, err := acc2.UserByEmail("a@example.com"); err != nil || got.TenantID != u.TenantID {
		t.Fatalf("account not in snapshot: %v", err)
	}
	pool2, _ := NewPool(filepath.Join(rep.Dir, "tenants"), 4, opener)
	defer pool2.Close()
	mem2, rel2, err := pool2.Acquire(u.TenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rel2()
	res, err := mem2.Recall("yellow submarine helsinki", 3)
	if err != nil || len(res.VectorHits) == 0 || !strings.Contains(res.VectorHits[0].Text, "canary") {
		t.Fatalf("memory not restored: %v %+v", err, res)
	}
	if !mem2.CapturePaused() {
		t.Error("pause flag not restored")
	}
	if _, err := Snapshot(data, out, time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)); err == nil {
		t.Error("overwrote an existing snapshot")
	}
}

func TestPruneKeepsNewestAndOnlyItsOwn(t *testing.T) {
	out := t.TempDir()
	for _, n := range []string{"memport-20261201-030000", "memport-20261202-030000", "memport-20261203-030000", "memport-20261204-030000.partial", "photos", "memport-notes"} {
		os.MkdirAll(filepath.Join(out, n), 0o700)
	}
	removed, err := Prune(out, 2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "memport-20261204-030000.partial,memport-20261201-030000" {
		t.Fatalf("removed %v", removed)
	}
	for _, keep := range []string{"memport-20261202-030000", "memport-20261203-030000", "photos", "memport-notes"} {
		if _, err := os.Stat(filepath.Join(out, keep)); err != nil {
			t.Errorf("%s was deleted", keep)
		}
	}
}

func TestLatestAndTar(t *testing.T) {
	out := t.TempDir()
	for _, n := range []string{"memport-20261201-030000", "memport-20261203-030000", "memport-20261204-030000.partial"} {
		os.MkdirAll(filepath.Join(out, n, "tenants"), 0o700)
	}
	os.WriteFile(filepath.Join(out, "memport-20261203-030000", "accounts.db"), []byte("db"), 0o600)
	dir, err := Latest(out)
	if err != nil || filepath.Base(dir) != "memport-20261203-030000" {
		t.Fatalf("latest %s %v", dir, err)
	}
	var buf strings.Builder
	if err := WriteTar(&buf, dir); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(strings.NewReader(buf.String()))
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	if strings.Join(names, ",") != "memport-20261203-030000/,memport-20261203-030000/accounts.db,memport-20261203-030000/tenants/" {
		t.Fatalf("tar entries %v", names)
	}
}
