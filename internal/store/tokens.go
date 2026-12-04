package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Token is a named agent token (only its hash is stored).
type Token struct {
	ID         int64
	Name       string
	CreatedAt  time.Time
	LastUsedAt time.Time
	Revoked    bool
}

// CreateToken makes a named token and returns its value once.
func (s *Store) CreateToken(ctx context.Context, name string) (Token, string, error) {
	name, err := cleanName(name)
	if err != nil {
		return Token{}, "", err
	}
	value := RandomToken()
	r, err := s.db.ExecContext(ctx, "INSERT INTO tokens(name, hash, created_at) VALUES (?, ?, ?)", name, Hash(value), s.now().Unix())
	if err != nil {
		return Token{}, "", uniqueErr(err)
	}
	id, _ := r.LastInsertId()
	return Token{ID: id, Name: name, CreatedAt: s.now().UTC()}, value, nil
}

// SeedToken stores value as the token called name if no token has that name yet.
// It lets a deployment hand gambar its first token through the environment.
func (s *Store) SeedToken(ctx context.Context, name, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO tokens(name, hash, created_at) VALUES (?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET hash = excluded.hash, revoked_at = NULL`, name, Hash(value), s.now().Unix())
	return err
}

// Tokens lists all tokens, newest first.
func (s *Store) Tokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, created_at, last_used_at, revoked_at FROM tokens ORDER BY created_at DESC, id DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var t Token
		var c int64
		var used, rev sql.NullInt64
		if err := rows.Scan(&t.ID, &t.Name, &c, &used, &rev); err != nil {
			return nil, err
		}
		t.CreatedAt, t.LastUsedAt, t.Revoked = time.Unix(c, 0).UTC(), fromUnix(used), rev.Valid
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken stops a token at once.
func (s *Store) RevokeToken(ctx context.Context, id int64) error {
	r, err := s.db.ExecContext(ctx, "UPDATE tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", s.now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Authenticate returns the live token matching value and records its use.
func (s *Store) Authenticate(ctx context.Context, value string) (Token, error) {
	var t Token
	var c int64
	err := s.db.QueryRowContext(ctx, "SELECT id, name, created_at FROM tokens WHERE hash = ? AND revoked_at IS NULL", Hash(value)).Scan(&t.ID, &t.Name, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.CreatedAt = time.Unix(c, 0).UTC()
	_, _ = s.db.ExecContext(ctx, "UPDATE tokens SET last_used_at = ? WHERE id = ?", s.now().Unix(), t.ID)
	return t, nil
}

// SessionDefaults apply to every image uploaded in a session.
type SessionDefaults struct {
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	AlbumID     int64    `json:"album_id,omitempty"`
	Public      bool     `json:"public"`
	ExpiresAt   int64    `json:"expires_at,omitempty"`
}

// Session is an upload session.
type Session struct {
	ID        int64
	TokenID   int64
	MaxFiles  int
	UsedFiles int
	Defaults  SessionDefaults
	Temporary bool
	ExpiresAt time.Time
}

// SessionTTL is how long an upload session accepts files.
const SessionTTL = 10 * time.Minute

// MaxSessionFiles bounds one session.
const MaxSessionFiles = 500

// CreateSession opens an upload session for a token and returns the secret part of its URL.
func (s *Store) CreateSession(ctx context.Context, tokenID int64, maxFiles int, d SessionDefaults, temporary bool) (Session, string, error) {
	if maxFiles < 1 || maxFiles > MaxSessionFiles {
		return Session{}, "", ErrInvalid
	}
	// Old sessions are removed here, when a new one is made; nothing runs on a timer.
	_, _ = s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at < ?", s.now().Add(-24*time.Hour).Unix())
	value := RandomToken()
	js, _ := json.Marshal(d)
	exp := s.now().Add(SessionTTL)
	r, err := s.db.ExecContext(ctx, `INSERT INTO sessions(hash, token_id, max_files, defaults, temporary, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, Hash(value), tokenID, maxFiles, string(js), b2i(temporary), exp.Unix(), s.now().Unix())
	if err != nil {
		return Session{}, "", err
	}
	id, _ := r.LastInsertId()
	return Session{ID: id, TokenID: tokenID, MaxFiles: maxFiles, Defaults: d, Temporary: temporary, ExpiresAt: exp.UTC()}, value, nil
}

// ErrSessionFull means the session already took its maximum number of files.
var ErrSessionFull = errors.New("session full")

// OpenSession finds a live session by its secret; the token behind it must still be live.
func (s *Store) OpenSession(ctx context.Context, value string) (Session, error) {
	var se Session
	var js string
	var temp int
	var exp int64
	err := s.db.QueryRowContext(ctx, `SELECT s.id, s.token_id, s.max_files, s.used_files, s.defaults, s.temporary, s.expires_at
		FROM sessions s JOIN tokens t ON t.id = s.token_id WHERE s.hash = ? AND t.revoked_at IS NULL`, Hash(value)).
		Scan(&se.ID, &se.TokenID, &se.MaxFiles, &se.UsedFiles, &js, &temp, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return se, ErrNotFound
	}
	if err != nil {
		return se, err
	}
	se.Temporary, se.ExpiresAt = temp == 1, time.Unix(exp, 0).UTC()
	if !s.now().Before(se.ExpiresAt) {
		return se, ErrNotFound
	}
	_ = json.Unmarshal([]byte(js), &se.Defaults)
	return se, nil
}

// TakeSlot reserves one file in a session, atomically.
func (s *Store) TakeSlot(ctx context.Context, id int64) error {
	r, err := s.db.ExecContext(ctx, "UPDATE sessions SET used_files = used_files + 1 WHERE id = ? AND used_files < max_files", id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrSessionFull
	}
	return nil
}

// ReleaseSlot gives back a slot taken for a file that was then refused.
func (s *Store) ReleaseSlot(ctx context.Context, id int64) {
	_, _ = s.db.ExecContext(ctx, "UPDATE sessions SET used_files = used_files - 1 WHERE id = ? AND used_files > 0", id)
}

// DeletableBy reports whether an agent token may permanently delete the image: only temporary
// images uploaded through one of that token's own sessions (D30).
func (s *Store) DeletableBy(ctx context.Context, code string, tokenID int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM images i JOIN sessions s ON s.id = i.session_id
		WHERE i.code = ? AND i.temporary = 1 AND s.token_id = ? AND i.token_id = ?`, code, tokenID, tokenID).Scan(&n)
	return n == 1, err
}
