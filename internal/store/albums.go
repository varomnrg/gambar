package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Album is a folder album; each image is in at most one.
type Album struct {
	ID        int64
	Name      string
	Count     int
	Cover     string // code of the newest image, or ""
	CreatedAt time.Time
}

// SmartAlbum is a saved rule.
type SmartAlbum struct {
	ID        int64
	Name      string
	Rule      Rule
	CreatedAt time.Time
}

func cleanName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || len([]rune(n)) > 80 {
		return "", fmt.Errorf("%w: a name needs 1 to 80 characters", ErrInvalid)
	}
	return n, nil
}

func uniqueErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return ErrConflict
	}
	return err
}

// Albums lists folder albums with counts (Trash excluded) and a cover.
func (s *Store) Albums(ctx context.Context) ([]Album, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.name, a.created_at,
		(SELECT count(*) FROM images WHERE album_id = a.id AND trashed_at IS NULL),
		coalesce((SELECT code FROM images WHERE album_id = a.id AND trashed_at IS NULL ORDER BY created_at DESC LIMIT 1), '')
		FROM albums a ORDER BY a.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Album
	for rows.Next() {
		var a Album
		var c int64
		if err := rows.Scan(&a.ID, &a.Name, &c, &a.Count, &a.Cover); err != nil {
			return nil, err
		}
		a.CreatedAt = time.Unix(c, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// AlbumByName finds a folder album.
func (s *Store) AlbumByName(ctx context.Context, name string) (Album, error) {
	var a Album
	var c int64
	err := s.db.QueryRowContext(ctx, "SELECT id, name, created_at FROM albums WHERE name = ?", strings.TrimSpace(name)).Scan(&a.ID, &a.Name, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	a.CreatedAt = time.Unix(c, 0).UTC()
	return a, err
}

// AlbumByID finds a folder album.
func (s *Store) AlbumByID(ctx context.Context, id int64) (Album, error) {
	var a Album
	var c int64
	err := s.db.QueryRowContext(ctx, "SELECT id, name, created_at FROM albums WHERE id = ?", id).Scan(&a.ID, &a.Name, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	a.CreatedAt = time.Unix(c, 0).UTC()
	return a, err
}

// CreateAlbum makes a folder album.
func (s *Store) CreateAlbum(ctx context.Context, name string) (Album, error) {
	name, err := cleanName(name)
	if err != nil {
		return Album{}, err
	}
	r, err := s.db.ExecContext(ctx, "INSERT INTO albums(name, created_at) VALUES (?, ?)", name, s.now().Unix())
	if err != nil {
		return Album{}, uniqueErr(err)
	}
	id, _ := r.LastInsertId()
	return Album{ID: id, Name: name, CreatedAt: s.now().UTC()}, nil
}

// EnsureAlbum returns the album called name, creating it if needed.
func (s *Store) EnsureAlbum(ctx context.Context, name string) (Album, error) {
	if a, err := s.AlbumByName(ctx, name); err == nil {
		return a, nil
	}
	a, err := s.CreateAlbum(ctx, name)
	if errors.Is(err, ErrConflict) {
		return s.AlbumByName(ctx, name)
	}
	return a, err
}

// RenameAlbum renames a folder album.
func (s *Store) RenameAlbum(ctx context.Context, id int64, name string) error {
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	r, err := s.db.ExecContext(ctx, "UPDATE albums SET name = ? WHERE id = ?", name, id)
	if err != nil {
		return uniqueErr(err)
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAlbum removes a folder album; its images stay, without an album.
func (s *Store) DeleteAlbum(ctx context.Context, id int64) error {
	r, err := s.db.ExecContext(ctx, "DELETE FROM albums WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SmartAlbums lists saved rules.
func (s *Store) SmartAlbums(ctx context.Context) ([]SmartAlbum, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, rule, created_at FROM smart_albums ORDER BY name COLLATE NOCASE")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SmartAlbum
	for rows.Next() {
		var a SmartAlbum
		var js string
		var c int64
		if err := rows.Scan(&a.ID, &a.Name, &js, &c); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(js), &a.Rule)
		a.CreatedAt = time.Unix(c, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// SmartAlbum returns one saved rule by id or, when id is 0, by name.
func (s *Store) SmartAlbum(ctx context.Context, id int64, name string) (SmartAlbum, error) {
	var a SmartAlbum
	var js string
	var c int64
	q, arg := "SELECT id, name, rule, created_at FROM smart_albums WHERE id = ?", any(id)
	if id == 0 {
		q, arg = "SELECT id, name, rule, created_at FROM smart_albums WHERE name = ?", strings.TrimSpace(name)
	}
	err := s.db.QueryRowContext(ctx, q, arg).Scan(&a.ID, &a.Name, &js, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	_ = json.Unmarshal([]byte(js), &a.Rule)
	a.CreatedAt = time.Unix(c, 0).UTC()
	return a, nil
}

// SaveSmartAlbum creates or replaces (by name) a smart album after validating its rule.
func (s *Store) SaveSmartAlbum(ctx context.Context, name string, r Rule) (SmartAlbum, error) {
	name, err := cleanName(name)
	if err != nil {
		return SmartAlbum{}, err
	}
	if _, _, err := s.compile(r); err != nil {
		return SmartAlbum{}, err
	}
	js, _ := json.Marshal(r)
	_, err = s.db.ExecContext(ctx, `INSERT INTO smart_albums(name, rule, created_at) VALUES (?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET rule = excluded.rule`, name, string(js), s.now().Unix())
	if err != nil {
		return SmartAlbum{}, err
	}
	return s.SmartAlbum(ctx, 0, name)
}

// DeleteSmartAlbum removes a saved rule; no image changes.
func (s *Store) DeleteSmartAlbum(ctx context.Context, id int64) error {
	r, err := s.db.ExecContext(ctx, "DELETE FROM smart_albums WHERE id = ?", id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Tags lists every tag in use with its count (Trash excluded).
func (s *Store) Tags(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tag, count(*) FROM tags JOIN images USING (code)
		WHERE images.trashed_at IS NULL GROUP BY tag ORDER BY tag`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var t string
		var n int
		if err := rows.Scan(&t, &n); err != nil {
			return nil, err
		}
		out[t] = n
	}
	return out, rows.Err()
}
