package webapi

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bots/memport/internal/hooks"
)

// The remote client memport-mcp --remote uses, against a real hosted
// handler: save, recall, stats and forget all reach the token's account.
func TestRemoteClientMemoryCalls(t *testing.T) {
	e := newHostedEnv(t, 0)
	full, _ := e.newToken(e.cb, "laptop", "full")
	srv := httptest.NewServer(e.h)
	defer srv.Close()
	tf := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tf, []byte(full+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := hooks.LoadRemote(srv.URL, tf)
	if err != nil {
		t.Fatal(err)
	}

	res, err := r.Remember("The build server has 64 GB of RAM and 16 cores.", "agent")
	if err != nil || !res.Stored {
		t.Fatalf("remember: %+v %v", res, err)
	}
	rec, err := r.Recall("how much RAM does the build server have", 5)
	if err != nil || len(rec.VectorHits) == 0 || !strings.Contains(rec.VectorHits[0].Text, "64 GB") {
		t.Fatalf("recall: %+v %v", rec, err)
	}
	if !strings.Contains(rec.AsText(), "64 GB") {
		t.Fatalf("recall text: %s", rec.AsText())
	}
	st, err := r.Stats()
	if err != nil || st.VectorChunks != 1 || st.Root != "" {
		t.Fatalf("stats: %+v %v", st, err)
	}
	ok, err := r.Forget(rec.VectorHits[0].ID)
	if err != nil || !ok {
		t.Fatalf("forget: %v %v", ok, err)
	}
	ok, err = r.Forget(rec.VectorHits[0].ID)
	if err != nil || ok {
		t.Fatalf("forget again: want false, nil; got %v %v", ok, err)
	}
}
