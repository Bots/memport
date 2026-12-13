package memory

import (
	"strings"
	"testing"
)

func TestRememberScrubsSecretsFromEveryTier(t *testing.T) {
	m := newTestMemory(t)
	token := "ghp_" + strings.Repeat("aB3", 12)
	res, err := m.Remember("my github token is "+token, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Redacted) == 0 {
		t.Fatalf("expected Redacted to be reported, got %+v", res)
	}
	recent, err := m.Recent(10, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range recent {
		if strings.Contains(h.Text, token) {
			t.Fatalf("token stored in vector tier: %q", h.Text)
		}
	}
	facts, _ := m.Structured.AllFacts()
	for _, f := range facts {
		if strings.Contains(f.Value, token) {
			t.Fatalf("token stored as fact: %+v", f)
		}
	}

	if err := m.SetFact("self", "db_url", "postgres://me:hunter2pw@db/app", "manual"); err != nil {
		t.Fatal(err)
	}
	f, _ := m.GetFact("self", "db_url")
	if f == nil || strings.Contains(f.Value, "hunter2pw") {
		t.Fatalf("SetFact kept the password: %+v", f)
	}
}

func TestForgetAndRecent(t *testing.T) {
	m := newTestMemory(t)
	if _, err := m.Remember("the CI test on the api repo keeps flaking", "", "hook:a:1"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember("deploys go through Caddy on the hetzner box", "", "hook:a:2"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remember("a manual note", "", "cli"); err != nil {
		t.Fatal(err)
	}

	hooked, err := m.Recent(10, "hook:")
	if err != nil {
		t.Fatal(err)
	}
	if len(hooked) != 2 || hooked[0].Source != "hook:a:2" {
		t.Fatalf("Recent(hook:) = %+v", hooked)
	}

	ok, err := m.Forget(hooked[0].ID)
	if err != nil || !ok {
		t.Fatalf("Forget: %v %v", ok, err)
	}
	if ok, _ := m.Forget(hooked[0].ID); ok {
		t.Fatal("second Forget of the same id reported success")
	}
	n, err := m.ForgetSource("hook:a:1")
	if err != nil || n != 1 {
		t.Fatalf("ForgetSource = %d, %v", n, err)
	}
	all, _ := m.Recent(10, "")
	if len(all) != 1 || all[0].Source != "cli" {
		t.Fatalf("after forgetting: %+v", all)
	}
}

func TestCapturePause(t *testing.T) {
	m := newTestMemory(t)
	if m.CapturePaused() {
		t.Fatal("paused by default")
	}
	if err := m.SetCapturePaused(true); err != nil {
		t.Fatal(err)
	}
	if !m.CapturePaused() {
		t.Fatal("not paused after SetCapturePaused(true)")
	}
	st, _ := m.Stats()
	if !st.CapturePaused {
		t.Fatal("Stats doesn't report the pause")
	}
	if err := m.SetCapturePaused(false); err != nil {
		t.Fatal(err)
	}
	if err := m.SetCapturePaused(false); err != nil {
		t.Fatalf("resuming twice: %v", err)
	}
	if m.CapturePaused() {
		t.Fatal("still paused")
	}
}
