package hooks

import (
	"strings"
	"testing"

	"github.com/Bots/memport/internal/embeddings"
	"github.com/Bots/memport/internal/memory"
)

// realish stands in for a real embedding model (it isn't the hash
// fallback, so near-copy detection is on) while staying deterministic.
type realish struct{ *embeddings.HashEmbedder }

func (realish) Name() string { return "test:realish" }

func newRealishMem(t *testing.T) *memory.PortableMemory {
	t.Helper()
	m, err := memory.Open(t.TempDir(), memory.Options{Embedder: realish{embeddings.NewHashEmbedder()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

func TestRememberSkipsNearCopies(t *testing.T) {
	m := newRealishMem(t)
	base := "The deploy runs from the Forgejo runner on the Hetzner box, and Caddy fronts both apps behind one certificate."
	if r, _ := m.Remember(base, "hook:a"); !r.Stored {
		t.Fatal("first not stored")
	}
	r, _ := m.Remember(base+" ", "hook:b") // trims to the same, exact copy
	if r.Stored {
		t.Fatal("exact copy stored")
	}
	r, _ = m.Remember(strings.Replace(base, "The deploy", "the deploy", 1)+"!", "hermes:x")
	if r.Stored || !strings.Contains(r.Reason, "near copy") {
		t.Fatalf("near copy: %+v", r)
	}
	r, _ = m.Remember("Staging runs three nodes in Helsinki and gets reset every Sunday night.", "hook:a")
	if !r.Stored {
		t.Fatalf("a different memory was skipped: %+v", r)
	}
}

func TestPruneTrashesOldJunkButNeverSavedNotes(t *testing.T) {
	m := newMem(t) // hash fallback: no near-copy pass
	keep := []struct{ text, src string }{
		{Turn("how do we deploy?", "With the Forgejo runner on the Hetzner box; Caddy fronts it."), "hook:claude-code:s"},
		{"No idea is what I said, but the build server has 64 GB of RAM.", "web"}, // saved on purpose
		{`{"a":1,"b":2,"c":[3,4,5],"d":{"e":6,"f":7},"g":"h","i":[8,9,10,11,12,13,14,15,16]}`, "cli"},
	}
	junk := []struct{ text, src string }{
		{Turn("how big is the build server?", "No idea, nothing I can see says."), "hermes:local-x"},
		{Turn("yo", "Hey, what do you need?"), "hook:claude-code:s"},
		{`_params":748494643824,"size":258397641808,"ftype":"IQ2_M - 2.7 bpw"}}]}% </pasted_content id="e3db">`, "hook:claude-code:s"},
	}
	// store directly, as older versions did (Capture would skip these now)
	ids := map[string]int64{}
	for _, x := range append(keep, junk...) {
		if _, err := m.Remember(x.text, x.src); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := m.Vector.All()
	for _, c := range all {
		ids[c.Text] = c.ID
	}

	dry, err := Prune(m, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry) != len(junk) {
		t.Fatalf("dry run found %d, want %d: %+v", len(dry), len(junk), dry)
	}
	if n, _ := m.Vector.Count(); n != len(keep)+len(junk) {
		t.Fatal("dry run changed something")
	}
	if _, err := Prune(m, false); err != nil {
		t.Fatal(err)
	}
	if n, _ := m.Vector.Count(); n != len(keep) {
		t.Fatalf("after prune %d left, want %d", n, len(keep))
	}
	trash, _ := m.Trash()
	if len(trash) != len(junk) || trash[0].DeletedBy != "prune" {
		t.Fatalf("trash: %+v", trash)
	}
}

func TestCaptureStripsPastes(t *testing.T) {
	m := newMem(t)
	text := Turn(`why won't it start? <pasted_content id="x">`+strings.Repeat("0x7f3a 12:00:01 ERR ", 40)+`</pasted_content id="x">`,
		"The port was taken by the old llama-server; I stopped it and the new one is up on 8081.")
	if r, err := Capture(m, text, "hook:t"); err != nil || !r.Stored {
		t.Fatalf("%+v %v", r, err)
	}
	all, _ := m.Vector.All()
	if len(all) != 1 || strings.Contains(all[0].Text, "ERR") || !strings.Contains(all[0].Text, "[pasted text") || !strings.Contains(all[0].Text, "8081") {
		t.Fatalf("stored: %+v", all)
	}
}
