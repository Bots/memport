// Package accounts is the user store for hosted (multi-tenant)
// memport-web: accounts, revocable sessions, the waitlist, and
// one-time invite/reset links. It knows nothing about memory: an
// account only carries the id of its tenant directory.
//
// Secrets are never stored in the clear: passwords as PBKDF2 hashes,
// session and link tokens as SHA-256 of 32 random bytes (they are
// high-entropy, so a fast hash is enough; the database alone can't be
// used to log in).
package accounts

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Bots/memport/internal/passhash"
	"github.com/Bots/memport/internal/sqliteutil"
)

const schema = `
CREATE TABLE IF NOT EXISTS users (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    email     TEXT NOT NULL UNIQUE,
    pw_hash   TEXT NOT NULL DEFAULT '',
    tenant_id TEXT NOT NULL UNIQUE,
    is_admin  INTEGER NOT NULL DEFAULT 0,
    created   INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
    token_hash TEXT PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created    INTEGER NOT NULL,
    expires    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);
CREATE TABLE IF NOT EXISTS waitlist (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    email   TEXT NOT NULL UNIQUE,
    note    TEXT NOT NULL DEFAULT '',
    status  TEXT NOT NULL DEFAULT 'pending',
    created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS api_tokens (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    scope      TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    created    INTEGER NOT NULL,
    last_used  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_tokens_user ON api_tokens(user_id);
CREATE TABLE IF NOT EXISTS links (
    token_hash TEXT PRIMARY KEY,
    purpose    TEXT NOT NULL,
    email      TEXT NOT NULL,
    expires    INTEGER NOT NULL,
    used       INTEGER NOT NULL DEFAULT 0
);
`

var (
	ErrBadLogin       = errors.New("wrong email or password")
	ErrBadLink        = errors.New("this link is invalid, used or expired")
	ErrExists         = errors.New("an account with that email already exists")
	ErrBadEmail       = errors.New("that doesn't look like an email address")
	ErrNoSuchUser     = errors.New("no such account")
	ErrWaitlistFull   = errors.New("the waitlist is full right now; try again later")
	ErrBadToken       = errors.New("invalid or revoked token")
	ErrTooManyTokens  = errors.New("too many tokens; revoke one first")
	ErrGoogleMismatch = errors.New("this account is linked to a different Google account")
)

// MaxPendingWaitlist caps unreviewed waitlist entries, so a script
// can't fill the database.
const MaxPendingWaitlist = 1000

type User struct {
	ID       int64     `json:"id"`
	Email    string    `json:"email"`
	TenantID string    `json:"-"`
	IsAdmin  bool      `json:"is_admin"`
	Created  time.Time `json:"created"`
	// HasPassword is false until an invite/reset link is used.
	HasPassword bool `json:"has_password"`
}

type WaitlistEntry struct {
	ID      int64     `json:"id"`
	Email   string    `json:"email"`
	Note    string    `json:"note"`
	Status  string    `json:"status"` // pending | invited | declined
	Created time.Time `json:"created"`
}

type Store struct {
	db  *sql.DB
	now func() time.Time
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", sqliteutil.DSN(path)+"&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	if err := sqliteutil.ExecSchemaWithRetry(db, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("accounts: schema: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("accounts: migrate: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	return &Store{db: db, now: time.Now}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// NormalizeEmail lower-cases and validates an address.
func NormalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if len(email) > 254 {
		return "", ErrBadEmail
	}
	a, err := mail.ParseAddress(email)
	if err != nil || a.Address != email || !strings.Contains(email[strings.LastIndex(email, "@")+1:], ".") {
		return "", ErrBadEmail
	}
	return email, nil
}

func randomToken() (token, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, hashToken(token)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewTenantID is 128 random bits; tenant directories are named by it
// and it never comes from user input.
func NewTenantID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// ValidTenantID guards every place a tenant id becomes a path.
func ValidTenantID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}

const userCols = `id, email, pw_hash, tenant_id, is_admin, created`

func scanUser(row interface{ Scan(...any) error }) (*User, string, error) {
	var u User
	var hash string
	var admin int
	var created int64
	if err := row.Scan(&u.ID, &u.Email, &hash, &u.TenantID, &admin, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNoSuchUser
		}
		return nil, "", err
	}
	u.IsAdmin = admin == 1
	u.Created = time.Unix(created, 0)
	u.HasPassword = hash != ""
	return &u, hash, nil
}

// CreateUser adds an account with no password yet; it gets one
// through an invite or reset link. tenantID "" makes a fresh one.
func (s *Store) CreateUser(email string, admin bool, tenantID string) (*User, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return nil, err
	}
	if tenantID == "" {
		tenantID = NewTenantID()
	}
	if !ValidTenantID(tenantID) {
		return nil, errors.New("accounts: bad tenant id")
	}
	a := 0
	if admin {
		a = 1
	}
	_, err = s.db.Exec(`INSERT INTO users (email, tenant_id, is_admin, created) VALUES (?, ?, ?, ?)`,
		email, tenantID, a, s.now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrExists
		}
		return nil, err
	}
	return s.UserByEmail(email)
}

func (s *Store) UserByEmail(email string) (*User, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return nil, ErrNoSuchUser
	}
	u, _, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE email = ?`, email))
	return u, err
}

func (s *Store) UserByID(id int64) (*User, error) {
	u, _, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
	return u, err
}

func (s *Store) Users() ([]User, error) {
	rows, err := s.db.Query(`SELECT ` + userCols + ` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, _, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// Authenticate checks an email and password. Unknown emails take as
// long as wrong passwords and give the same error.
func (s *Store) Authenticate(email, password string) (*User, error) {
	var u *User
	hash := ""
	if norm, err := NormalizeEmail(email); err == nil {
		var uerr error
		u, hash, uerr = scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE email = ?`, norm))
		if uerr != nil && !errors.Is(uerr, ErrNoSuchUser) {
			return nil, uerr
		}
	}
	if !passhash.VerifyOrDummy(hash, password) {
		return nil, ErrBadLogin
	}
	return u, nil
}

// SetPassword changes a password and ends every session of that user.
func (s *Store) SetPassword(userID int64, password string) error {
	h, err := passhash.Hash(password)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE users SET pw_hash = ? WHERE id = ?`, h, userID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteUser removes the account and its sessions. The caller removes
// the tenant directory.
func (s *Store) DeleteUser(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, userID)
	return err
}

// ---- sessions -----------------------------------------------------

// NewSession returns a cookie value; only its hash is stored.
func (s *Store) NewSession(userID int64, ttl time.Duration) (string, time.Time, error) {
	token, h := randomToken()
	exp := s.now().Add(ttl)
	_, err := s.db.Exec(`INSERT INTO sessions (token_hash, user_id, created, expires) VALUES (?, ?, ?, ?)`,
		h, userID, s.now().Unix(), exp.Unix())
	return token, exp, err
}

// SessionUser resolves a cookie value to its user, or ErrNoSuchUser.
func (s *Store) SessionUser(token string) (*User, error) {
	if token == "" || len(token) > 100 {
		return nil, ErrNoSuchUser
	}
	u, _, err := scanUser(s.db.QueryRow(`SELECT u.id, u.email, u.pw_hash, u.tenant_id, u.is_admin, u.created
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires > ?`, hashToken(token), s.now().Unix()))
	return u, err
}

func (s *Store) EndSession(token string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}

func (s *Store) EndAllSessions(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// PruneSessions drops expired sessions and links.
func (s *Store) PruneSessions() error {
	now := s.now().Unix()
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE expires <= ?`, now); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM links WHERE expires <= ? OR used = 1`, now)
	return err
}

// ---- waitlist -----------------------------------------------------

// JoinWaitlist records a request. Joining twice, or with an email that
// already has an account, quietly succeeds, so the form can't be used
// to find out who has an account.
func (s *Store) JoinWaitlist(email, note string) error {
	email, err := NormalizeEmail(email)
	if err != nil {
		return err
	}
	note = strings.TrimSpace(note)
	if len(note) > 500 {
		note = note[:500]
	}
	var pending int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM waitlist WHERE status = 'pending'`).Scan(&pending); err != nil {
		return err
	}
	if pending >= MaxPendingWaitlist {
		return ErrWaitlistFull
	}
	if _, err := s.UserByEmail(email); err == nil {
		return nil
	}
	_, err = s.db.Exec(`INSERT INTO waitlist (email, note, created) VALUES (?, ?, ?) ON CONFLICT(email) DO NOTHING`,
		email, note, s.now().Unix())
	return err
}

func (s *Store) Waitlist() ([]WaitlistEntry, error) {
	rows, err := s.db.Query(`SELECT id, email, note, status, created FROM waitlist ORDER BY status = 'pending' DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WaitlistEntry
	for rows.Next() {
		var e WaitlistEntry
		var created int64
		if err := rows.Scan(&e.ID, &e.Email, &e.Note, &e.Status, &created); err != nil {
			return nil, err
		}
		e.Created = time.Unix(created, 0)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) waitlistEmail(id int64) (string, error) {
	var email string
	err := s.db.QueryRow(`SELECT email FROM waitlist WHERE id = ?`, id).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNoSuchUser
	}
	return email, err
}

// Approve turns a waitlist entry into an account and returns a
// one-time link token for it to set a password.
func (s *Store) Approve(waitlistID int64, ttl time.Duration) (string, string, error) {
	email, err := s.waitlistEmail(waitlistID)
	if err != nil {
		return "", "", err
	}
	if _, err := s.CreateUser(email, false, ""); err != nil && !errors.Is(err, ErrExists) {
		return "", "", err
	}
	token, err := s.NewLink("set-password", email, ttl)
	if err != nil {
		return "", "", err
	}
	_, err = s.db.Exec(`UPDATE waitlist SET status = 'invited' WHERE id = ?`, waitlistID)
	return email, token, err
}

func (s *Store) Decline(waitlistID int64) error {
	_, err := s.db.Exec(`UPDATE waitlist SET status = 'declined' WHERE id = ?`, waitlistID)
	return err
}

// ---- one-time links -----------------------------------------------

// NewLink makes a one-time set-password token for an existing account
// (an invite or a reset). Older unused links for that email stop
// working.
func (s *Store) NewLink(purpose, email string, ttl time.Duration) (string, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return "", err
	}
	if _, err := s.UserByEmail(email); err != nil {
		return "", err
	}
	token, h := randomToken()
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE links SET used = 1 WHERE email = ? AND used = 0`, email); err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO links (token_hash, purpose, email, expires) VALUES (?, ?, ?, ?)`,
		h, purpose, email, s.now().Add(ttl).Unix()); err != nil {
		return "", err
	}
	return token, tx.Commit()
}

// LinkEmail tells the set-password page whose account a link is for,
// without using it up.
func (s *Store) LinkEmail(token string) (string, error) {
	var email string
	err := s.db.QueryRow(`SELECT email FROM links WHERE token_hash = ? AND used = 0 AND expires > ?`,
		hashToken(token), s.now().Unix()).Scan(&email)
	if err != nil {
		return "", ErrBadLink
	}
	return email, nil
}

// RedeemLink sets the password for the link's account and uses the
// link up. All of that account's sessions end.
func (s *Store) RedeemLink(token, password string) (*User, error) {
	if err := passhash.Check(password); err != nil {
		return nil, err
	}
	email, err := s.LinkEmail(token)
	if err != nil {
		return nil, err
	}
	res, err := s.db.Exec(`UPDATE links SET used = 1 WHERE token_hash = ? AND used = 0`, hashToken(token))
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrBadLink // lost a race with another redeem
	}
	u, err := s.UserByEmail(email)
	if err != nil {
		return nil, ErrBadLink
	}
	if err := s.SetPassword(u.ID, password); err != nil {
		return nil, err
	}
	return s.UserByID(u.ID)
}
