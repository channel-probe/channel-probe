package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// Roles of an access token. A viewer reads the board and the runs behind it.
// An admin does everything, including changing channels and settings and
// issuing tokens.
const (
	RoleViewer = "viewer"
	RoleAdmin  = "admin"
)

// TokenPrefix starts every issued token, so one is recognisable in a log or
// a configuration file, and can be told from the token of the file.
const TokenPrefix = "cp_"

const tokenSchema = `
CREATE TABLE IF NOT EXISTS access_tokens (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	role TEXT NOT NULL,
	hash TEXT NOT NULL UNIQUE,
	hint TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0,
	created_by TEXT NOT NULL DEFAULT '',
	expires_at INTEGER NOT NULL DEFAULT 0,
	last_used_at INTEGER NOT NULL DEFAULT 0,
	revoked_at INTEGER NOT NULL DEFAULT 0
);
`

// Token is an issued access token as stored. The token itself is not kept:
// Hint shows how it starts and ends, enough to tell two apart.
type Token struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	Hint      string `json:"hint"`
	CreatedAt int64  `json:"created_at"`
	// CreatedBy names the token that issued this one.
	CreatedBy string `json:"created_by"`
	// ExpiresAt is 0 for a token that does not expire.
	ExpiresAt  int64 `json:"expires_at"`
	LastUsedAt int64 `json:"last_used_at"`
	// RevokedAt is 0 for a token that is still valid.
	RevokedAt int64 `json:"revoked_at"`
}

// Usable says the token is neither revoked nor past its expiry at now.
func (t Token) Usable(now int64) bool {
	return t.RevokedAt == 0 && (t.ExpiresAt == 0 || now < t.ExpiresAt)
}

// hashToken is what the store keeps of a token. Tokens are long random
// strings, so a plain SHA-256 is enough: there is nothing to guess.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func randomString(bytes int) (string, error) {
	raw := make([]byte, bytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

const tokenColumns = "id, name, role, hint, created_at, created_by, expires_at, last_used_at, revoked_at"

func scanToken(row interface{ Scan(...any) error }) (Token, error) {
	var t Token
	err := row.Scan(&t.ID, &t.Name, &t.Role, &t.Hint, &t.CreatedAt, &t.CreatedBy, &t.ExpiresAt, &t.LastUsedAt, &t.RevokedAt)
	return t, err
}

// CreateToken issues a token and returns it once: the store keeps its hash,
// so it can not be shown again. expiresAt is 0 for a token that does not
// expire.
func (s *Store) CreateToken(ctx context.Context, name string, role string, createdBy string, expiresAt int64) (Token, string, error) {
	if role != RoleViewer && role != RoleAdmin {
		return Token{}, "", errors.New("role must be viewer or admin")
	}
	id, err := randomString(9)
	if err != nil {
		return Token{}, "", err
	}
	secret, err := randomString(32)
	if err != nil {
		return Token{}, "", err
	}
	plain := TokenPrefix + secret
	token := Token{
		ID: "tok_" + id, Name: name, Role: role,
		Hint:      plain[:len(TokenPrefix)+4] + "…" + plain[len(plain)-4:],
		CreatedAt: time.Now().Unix(), CreatedBy: createdBy, ExpiresAt: expiresAt,
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO access_tokens (id, name, role, hash, hint, created_at, created_by, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, token.ID, token.Name, token.Role, hashToken(plain), token.Hint, token.CreatedAt, token.CreatedBy, token.ExpiresAt)
	if err != nil {
		return Token{}, "", err
	}
	return token, plain, nil
}

// ListTokens returns every issued token, newest first, revoked ones included
// so there is a record of what was issued.
func (s *Store) ListTokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+tokenColumns+` FROM access_tokens ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := make([]Token, 0)
	for rows.Next() {
		token, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

// FindToken returns the stored token a presented token belongs to, whether
// or not it is still usable. It returns ErrNotFound for an unknown token.
func (s *Store) FindToken(ctx context.Context, presented string) (Token, error) {
	if !strings.HasPrefix(presented, TokenPrefix) {
		return Token{}, ErrNotFound
	}
	token, err := scanToken(s.db.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM access_tokens WHERE hash = ?`, hashToken(presented)))
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	return token, err
}

// TouchToken notes that a token was used. It writes at most once a minute
// per token, so a board that refreshes does not turn every read into a write.
func (s *Store) TouchToken(ctx context.Context, id string, now int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE access_tokens SET last_used_at = ? WHERE id = ? AND last_used_at < ?`, now, id, now-60)
	return err
}

// RevokeToken makes a token unusable from now on. Revoking twice keeps the
// first time. It returns ErrNotFound for an unknown id.
func (s *Store) RevokeToken(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE access_tokens SET revoked_at = CASE WHEN revoked_at = 0 THEN ? ELSE revoked_at END WHERE id = ?`, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetTokenExpiry changes when an issued token expires; 0 means never. No API
// route calls it yet: the API only issues tokens that expire in the future,
// and the tests use this to move an expiry into the past and see the token
// stop working. It is the store half of extending or shortening a token,
// should that be wanted on the page.
func (s *Store) SetTokenExpiry(ctx context.Context, id string, expiresAt int64) error {
	result, err := s.db.ExecContext(ctx, `UPDATE access_tokens SET expires_at = ? WHERE id = ?`, expiresAt, id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
