package hooks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type fakeServer struct {
	mu     sync.Mutex
	down   bool
	status int // when not down and not 0, answer this
	got    []string
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
		w.Write([]byte(`{"error":"refused"}`))
		return
	}
	var in struct{ Text string }
	json.NewDecoder(r.Body).Decode(&in)
	f.got = append(f.got, in.Text)
	w.Write([]byte(`{"stored":true}`))
}

func newRemote(t *testing.T, url string) *Remote {
	t.Helper()
	tf := filepath.Join(t.TempDir(), "token")
	os.WriteFile(tf, []byte("mp_test"), 0o600)
	r, err := LoadRemote(url, tf)
	if err != nil {
		t.Fatal(err)
	}
	r.SetSpoolDir(filepath.Join(t.TempDir(), "spool"))
	return r
}

func turn(n string) string {
	return Turn("what did we decide about "+n+"?", "We went with "+n+" because it was simplest to run on the box.")
}

func TestCapturesQueueWhileServerIsDownAndSendInOrder(t *testing.T) {
	f := &fakeServer{down: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	r := newRemote(t, srv.URL)

	for _, n := range []string{"one", "two", "three"} {
		res, err := r.Capture(turn(n), "hook:t")
		if err != nil || !strings.HasPrefix(res.Skipped, "queued") {
			t.Fatalf("down: %+v %v", res, err)
		}
	}
	if r.Queued() != 3 {
		t.Fatalf("queued %d", r.Queued())
	}
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	if res, err := r.Capture(turn("four"), "hook:t"); err != nil || !res.Stored {
		t.Fatalf("up: %+v %v", res, err)
	}
	if r.Queued() != 0 {
		t.Fatalf("still queued %d", r.Queued())
	}
	var order []string
	for _, g := range f.got {
		for _, n := range []string{"one", "two", "three", "four"} {
			if strings.Contains(g, "about "+n+"?") {
				order = append(order, n)
			}
		}
	}
	if strings.Join(order, " ") != "four one two three" {
		t.Fatalf("order %v", order)
	}
}

func TestQueueSkipsRefusalsAndUnreachableServerQueues(t *testing.T) {
	f := &fakeServer{status: http.StatusUnauthorized}
	srv := httptest.NewServer(f)
	r := newRemote(t, srv.URL)
	if _, err := r.Capture(turn("x"), "hook:t"); err == nil {
		t.Fatal("a refused token should be an error, not queued")
	}
	if r.Queued() != 0 {
		t.Fatal("refusal was queued")
	}
	srv.Close() // nothing listening: connection refused
	if res, err := r.Capture(turn("y"), "hook:t"); err != nil || r.Queued() != 1 {
		t.Fatalf("unreachable: %+v %v queued=%d", res, err, r.Queued())
	}
	// secrets are scrubbed before anything is written to disk
	r2 := newRemote(t, srv.URL)
	r2.Capture(Turn("save my key", "Sure: ghp_"+strings.Repeat("a", 36)+" is the deploy key, kept in the vault."), "hook:t")
	names := r2.queued()
	data, _ := os.ReadFile(filepath.Join(r2.spool, names[0]))
	if strings.Contains(string(data), "ghp_") {
		t.Fatalf("secret on disk: %s", data)
	}
	fi, _ := os.Stat(filepath.Join(r2.spool, names[0]))
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestTwoFlushersNeverSendTheSameEntry(t *testing.T) {
	f := &fakeServer{down: true}
	srv := httptest.NewServer(f)
	defer srv.Close()
	r := newRemote(t, srv.URL)
	for i := 0; i < 15; i++ {
		r.Capture(turn(string(rune('a'+i))), "hook:t")
	}
	f.mu.Lock()
	f.down = false
	f.mu.Unlock()
	r2 := *r // a second process sharing the folder
	var wg sync.WaitGroup
	for _, x := range []*Remote{r, &r2} {
		wg.Add(1)
		go func(x *Remote) { defer wg.Done(); x.Flush() }(x)
	}
	wg.Wait()
	seen := map[string]int{}
	for _, g := range f.got {
		seen[g]++
	}
	if len(f.got) != 15 || len(seen) != 15 {
		t.Fatalf("sent %d, distinct %d", len(f.got), len(seen))
	}
}
