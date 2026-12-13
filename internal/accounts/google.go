package accounts

import (
	"database/sql"
	"errors"
	"strings"
)

// migrate adds columns that newer versions need to an existing
// accounts.db. Each step is idempotent.
func migrate(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(users)`)
	if err != nil {
		return err
	}
	has := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		has[name] = true
	}
	rows.Close()
	if !has["google_sub"] {
		if _, err := db.Exec(`ALTER TABLE users ADD COLUMN google_sub TEXT`); err != nil {
			return err
		}
	}
	_, err = db.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_users_google_sub ON users(google_sub) WHERE google_sub IS NOT NULL`)
	return err
}

// GoogleLogin finds the account for a Google sign-in. Google's subject
// id is the identity: once an account is linked to one, only that
// Google account can sign in to it, even if someone later holds the
// same address at Google. The first sign-in links by verified email,
// so only addresses that already have an account (via the waitlist or
// an admin) get in: Google sign-in never creates accounts.
func (s *Store) GoogleLogin(sub, email string) (*User, error) {
	sub = strings.TrimSpace(sub)
	if sub == "" || len(sub) > 255 {
		return nil, ErrNoSuchUser
	}
	if u, _, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE google_sub = ?`, sub)); err == nil {
		return u, nil
	} else if !errors.Is(err, ErrNoSuchUser) {
		return nil, err
	}
	addr, err := NormalizeEmail(email)
	if err != nil {
		return nil, ErrNoSuchUser
	}
	var linked sql.NullString
	var id int64
	err = s.db.QueryRow(`SELECT id, google_sub FROM users WHERE email = ?`, addr).Scan(&id, &linked)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoSuchUser
	}
	if err != nil {
		return nil, err
	}
	if linked.Valid && linked.String != "" {
		return nil, ErrGoogleMismatch // linked to another Google account
	}
	res, err := s.db.Exec(`UPDATE users SET google_sub = ? WHERE id = ? AND google_sub IS NULL`, sub, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrGoogleMismatch // linked concurrently
	}
	return s.UserByID(id)
}

// UnlinkGoogle removes an account's Google link (admin or the user).
func (s *Store) UnlinkGoogle(userID int64) error {
	_, err := s.db.Exec(`UPDATE users SET google_sub = NULL WHERE id = ?`, userID)
	return err
}
