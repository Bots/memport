package accounts

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "accounts.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

const pw = "correct horse battery"

func TestInviteFlow(t *testing.T) {
	s := newStore(t)
	if err := s.JoinWaitlist("Ann@Example.com", "hi"); err != nil {
		t.Fatal(err)
	}
	if err := s.JoinWaitlist("ann@example.com", "again"); err != nil {
		t.Fatalf("second join should quietly succeed: %v", err)
	}
	wl, _ := s.Waitlist()
	if len(wl) != 1 || wl[0].Email != "ann@example.com" {
		t.Fatalf("waitlist = %+v", wl)
	}
	email, token, err := s.Approve(wl[0].ID, time.Hour)
	if err != nil || email != "ann@example.com" {
		t.Fatalf("approve: %v %v", email, err)
	}
	if _, err := s.Authenticate("ann@example.com", ""); !errors.Is(err, ErrBadLogin) {
		t.Fatal("account without a password must not log in with an empty one")
	}
	if got, err := s.LinkEmail(token); err != nil || got != email {
		t.Fatalf("LinkEmail = %q %v", got, err)
	}
	if _, err := s.RedeemLink(token, "short"); err == nil {
		t.Fatal("short password accepted")
	}
	u, err := s.RedeemLink(token, pw)
	if err != nil || !u.HasPassword || !ValidTenantID(u.TenantID) {
		t.Fatalf("redeem: %+v %v", u, err)
	}
	if _, err := s.RedeemLink(token, pw+"x"); !errors.Is(err, ErrBadLink) {
		t.Fatal("link worked twice")
	}
	if _, err := s.Authenticate("ANN@example.com ", pw); err != nil {
		t.Fatalf("login: %v", err)
	}
	if _, err := s.Authenticate("ann@example.com", "wrong password here"); !errors.Is(err, ErrBadLogin) {
		t.Fatal("wrong password accepted")
	}
	if _, err := s.Authenticate("nobody@example.com", pw); !errors.Is(err, ErrBadLogin) {
		t.Fatal("unknown email should give the same error")
	}
	if err := s.JoinWaitlist("ann@example.com", ""); err != nil {
		t.Fatal("joining with an existing account's email must not reveal it")
	}
}

func TestSessions(t *testing.T) {
	s := newStore(t)
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	u, _ := s.CreateUser("bo@example.com", false, "")
	tok, _, err := s.NewSession(u.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.SessionUser(tok); err != nil || got.ID != u.ID {
		t.Fatalf("session: %+v %v", got, err)
	}
	if _, err := s.SessionUser(tok + "x"); err == nil {
		t.Fatal("tampered token accepted")
	}
	now = now.Add(2 * time.Hour)
	if _, err := s.SessionUser(tok); err == nil {
		t.Fatal("expired session accepted")
	}
	tok2, _, _ := s.NewSession(u.ID, time.Hour)
	tok3, _, _ := s.NewSession(u.ID, time.Hour)
	if err := s.EndSession(tok2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(tok2); err == nil {
		t.Fatal("logged-out session still works")
	}
	if err := s.SetPassword(u.ID, pw); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(tok3); err == nil {
		t.Fatal("password change must end all sessions")
	}
}

func TestTenantIDsAndEmails(t *testing.T) {
	s := newStore(t)
	a, _ := s.CreateUser("a@example.com", false, "")
	b, _ := s.CreateUser("b@example.com", false, "")
	if a.TenantID == b.TenantID {
		t.Fatal("tenants share an id")
	}
	if _, err := s.CreateUser("A@example.com", false, ""); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate email: %v", err)
	}
	for _, bad := range []string{"", "nope", "a@b", "<a@example.com>", "a@example.com\nBcc: x@y.z"} {
		if _, err := s.CreateUser(bad, false, ""); !errors.Is(err, ErrBadEmail) {
			t.Errorf("CreateUser(%q) = %v", bad, err)
		}
	}
	for _, bad := range []string{"", "../x", "ABCDEF0123456789ABCDEF0123456789", "0123"} {
		if ValidTenantID(bad) {
			t.Errorf("ValidTenantID(%q) = true", bad)
		}
	}
	if _, err := s.NewLink("reset", "ghost@example.com", time.Hour); err == nil {
		t.Fatal("link for a missing account")
	}
}

func TestGoogleLoginLinksOnce(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "a.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	u, _ := s.CreateUser("pat@example.com", false, "")
	if _, err := s.GoogleLogin("g1", "nobody@example.com"); err != ErrNoSuchUser {
		t.Fatalf("unknown address: %v", err)
	}
	got, err := s.GoogleLogin("g1", "PAT@example.com")
	if err != nil || got.ID != u.ID {
		t.Fatalf("first link: %v", err)
	}
	if _, err := s.GoogleLogin("g2", "pat@example.com"); err != ErrGoogleMismatch {
		t.Fatalf("second google account: %v", err)
	}
	if got, err := s.GoogleLogin("g1", "renamed@example.com"); err != nil || got.ID != u.ID {
		t.Fatalf("linked sub with a new address: %v", err)
	}
	if err := s.UnlinkGoogle(u.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GoogleLogin("g2", "pat@example.com"); err != nil || got.ID != u.ID {
		t.Fatalf("relink after unlink: %v", err)
	}
	// reopening an existing database keeps the link (migration is idempotent)
	s.Close()
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got, err := s2.GoogleLogin("g2", "x@example.com"); err != nil || got.ID != u.ID {
		t.Fatalf("after reopen: %v", err)
	}
}
