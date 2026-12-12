package tenants

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bots/memport/internal/accounts"
	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/memory"
)

func opener(root string) (*memory.PortableMemory, error) {
	return memory.Open(root, memory.Options{Embedder: embeddings.NewHashEmbedder()})
}

func TestPoolIsolationEvictionAndImport(t *testing.T) {
	dir := t.TempDir()
	p, err := NewPool(filepath.Join(dir, "tenants"), 2, opener)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, bad := range []string{"", "..", "../../etc", strings.Repeat("A", 32)} {
		if _, _, err := p.Acquire(bad); err == nil {
			t.Errorf("Acquire(%q) accepted", bad)
		}
	}

	a, b, c := accounts.NewTenantID(), accounts.NewTenantID(), accounts.NewTenantID()
	ma, relA, _ := p.Acquire(a)
	if _, err := ma.Remember("alpha only note about helsinki", "", "t"); err != nil {
		t.Fatal(err)
	}
	mb, relB, _ := p.Acquire(b)
	if r, _ := mb.Recall("helsinki", 5); !r.IsEmpty() {
		t.Fatal("tenant b sees tenant a's memory")
	}
	relB()
	// a is still in use, so opening c must evict b, not a
	mc, relC, err := p.Acquire(c)
	if err != nil {
		t.Fatal(err)
	}
	relC()
	_ = mc
	if r, err := ma.Recall("helsinki", 5); err != nil || r.IsEmpty() {
		t.Fatalf("in-use memory was closed under a request: %v", err)
	}
	relA()

	// import a single-user root
	src := filepath.Join(dir, "legacy")
	legacy, _ := opener(src)
	if _, err := legacy.Remember("legacy memory of the laptop", "", "cli"); err != nil {
		t.Fatal(err)
	}
	legacy.Close()
	d := accounts.NewTenantID()
	if err := p.ImportRoot(src, d); err != nil {
		t.Fatal(err)
	}
	md, relD, _ := p.Acquire(d)
	if r, _ := md.Recall("legacy laptop", 5); r.IsEmpty() {
		t.Error("imported memory not found")
	}
	relD()
	if err := p.ImportRoot(src, d); err == nil {
		t.Error("import over existing data allowed")
	}
	if _, err := os.Stat(filepath.Join(src, "vectors.db")); err != nil {
		t.Error("import touched the source")
	}
	if n, err := p.Usage(d); err != nil || n == 0 {
		t.Errorf("usage = %d, %v", n, err)
	}
	if err := p.Remove(d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tenants", d)); !os.IsNotExist(err) {
		t.Error("Remove left the directory")
	}
}
