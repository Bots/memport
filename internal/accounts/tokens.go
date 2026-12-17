package accounts

import (
	"errors"
	"strings"
	"time"
)

// API tokens let agents and hooks on other machines reach one
// account's memory without a browser session. Like sessions, only a
// SHA-256 of the token is stored; the token itself is shown once.
//
// Scopes:
//   - ScopeCapture: save turns and recall context (what the hooks
//     need). It can't list, export, delete or change anything else,
//     so a leaked hook token can't dump the memory wholesale.
//   - ScopeFull: every memory endpoint, like the logged-in web app
//     (for MCP and the CLI). Never account or admin endpoints.
const (
	ScopeCapture = "capture"
	ScopeFull    = "full"

	TokenPrefix = "mp_"
	// MaxTokensPerUser keeps the list readable and bounds abuse.
	MaxTokensPerUser = 20
	// lastUsedEvery: how stale last_used may get, so a busy hook
	// doesn't write to accounts.db on every turn.
	lastUsedEvery = 10 * time.Minute
)

type Token struct {
	ID       int64     `json:"id"`
	Name     string    `json:"name"`
	Scope    string    `json:"scope"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"last_used,omitzero"`
}

func ValidScope(s string) bool { return s == ScopeCapture || s == ScopeFull }

// NewToken returns the token (shown to the user once) and its record.
func (s *Store) NewToken(userID int64, name, scope string) (string, *Token, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return "", nil, errors.New("give the token a name of up to 80 characters")
	}
	if !ValidScope(scope) {
		return "", nil, errors.New(`scope must be "capture" or "full"`)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM api_tokens WHERE user_id = ?`, userID).Scan(&n); err != nil {
		return "", nil, err
	}
	if n >= MaxTokensPerUser {
		return "", nil, ErrTooManyTokens
	}
	raw, _ := randomToken()
	token := TokenPrefix + raw
	now := s.now()
	res, err := s.db.Exec(`INSERT INTO api_tokens (user_id, name, scope, token_hash, created) VALUES (?, ?, ?, ?, ?)`,
		userID, name, scope, hashToken(token), now.Unix())
	if err != nil {
		return "", nil, err
	}
	id, _ := res.LastInsertId()
	return token, &Token{ID: id, Name: name, Scope: scope, Created: time.Unix(now.Unix(), 0)}, nil
}

func (s *Store) Tokens(userID int64) ([]Token, error) {
	rows, err := s.db.Query(`SELECT id, name, scope, created, last_used FROM api_tokens WHERE user_id = ? ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		var created, used int64
		if err := rows.Scan(&t.ID, &t.Name, &t.Scope, &created, &used); err != nil {
			return nil, err
		}
		t.Created = time.Unix(created, 0)
		if used > 0 {
			t.LastUsed = time.Unix(used, 0)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken deletes one of the user's tokens. Another user's token
// id is reported as not found.
func (s *Store) RevokeToken(userID, tokenID int64) error {
	res, err := s.db.Exec(`DELETE FROM api_tokens WHERE id = ? AND user_id = ?`, tokenID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrBadToken
	}
	return nil
}

// TokenUser resolves a bearer token to its account and scope.
func (s *Store) TokenUser(token string) (*User, string, error) {
	if !strings.HasPrefix(token, TokenPrefix) || len(token) > 100 {
		return nil, "", ErrBadToken
	}
	h := hashToken(token)
	var scope string
	var id, used int64
	err := s.db.QueryRow(`SELECT id, scope, last_used FROM api_tokens WHERE token_hash = ?`, h).Scan(&id, &scope, &used)
	if err != nil {
		return nil, "", ErrBadToken
	}
	u, _, err := scanUser(s.db.QueryRow(`SELECT u.id, u.email, u.pw_hash, u.tenant_id, u.is_admin, u.created
		FROM api_tokens t JOIN users u ON u.id = t.user_id WHERE t.id = ?`, id))
	if err != nil {
		return nil, "", ErrBadToken
	}
	if now := s.now(); now.Sub(time.Unix(used, 0)) > lastUsedEvery {
		_, _ = s.db.Exec(`UPDATE api_tokens SET last_used = ? WHERE id = ?`, now.Unix(), id)
	}
	return u, scope, nil
}

// TokenName is the name a token was given when it was made, or "" for
// an unknown token. For logs ("forgotten by token \"laptop\"").
func (s *Store) TokenName(token string) string {
	var name string
	_ = s.db.QueryRow(`SELECT name FROM api_tokens WHERE token_hash = ?`, hashToken(token)).Scan(&name)
	return name
}
