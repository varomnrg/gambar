package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Image is one stored image.
type Image struct {
	Code        string
	Ext         string
	MIME        string
	Bytes       int64
	Width       int
	Height      int
	Title       string
	Description string
	Public      bool
	Starred     bool
	AlbumID     int64 // 0 = none
	AlbumName   string
	ExpiresAt   time.Time // zero = never
	TrashedAt   time.Time // zero = not trashed
	TokenID     int64     // 0 = uploaded from the dashboard
	Uploader    string    // token name, or "" for Timothy
	SessionID   int64
	Temporary   bool
	Tags        []string

	// Private photo details.
	CameraMake  string
	CameraModel string
	Lens        string
	TakenAt     time.Time
	GPS         bool
	GPSLat      float64
	GPSLon      float64
	Orientation int
	XMP         string
	MetaBytes   int64
	OCRText     string
	OCRState    string
	ThumbState  string

	CreatedAt time.Time
	UpdatedAt time.Time
}

// Expired reports whether the image's expiry has passed at now.
func (i Image) Expired(now time.Time) bool { return !i.ExpiresAt.IsZero() && !now.Before(i.ExpiresAt) }

// Trashed reports whether the image is in the Trash.
func (i Image) Trashed() bool { return !i.TrashedAt.IsZero() }

// Served reports whether the public file may be served at now.
func (i Image) Served(now time.Time) bool { return i.Public && !i.Trashed() && !i.Expired(now) }

// Filename is the public file name, code plus extension.
func (i Image) Filename() string { return i.Code + "." + i.Ext }

// Paths of an image's files relative to the data dir, fanned out by the code's first two characters.
func fanout(kind, code, ext string) string {
	return filepath.Join(kind, code[:2], code+ext)
}

// ImagePath is the public file.
func (s *Store) ImagePath(code, ext string) string {
	return filepath.Join(s.Dir, fanout("img", code, "."+ext))
}

// ThumbPath is the thumbnail.
func (s *Store) ThumbPath(code string) string {
	return filepath.Join(s.Dir, fanout("thumb", code, ".jpg"))
}

// MetaPath is the saved original metadata blocks.
func (s *Store) MetaPath(code string) string {
	return filepath.Join(s.Dir, fanout("meta", code, ".bin"))
}

// TempDir is where uploads are written before they are committed.
func (s *Store) TempDir() string { return filepath.Join(s.Dir, "tmp") }

// NewImage describes an image being committed. Files are temp paths moved into place.
type NewImage struct {
	Code        string
	Ext, MIME   string
	Bytes       int64
	Width       int
	Height      int
	Title       string
	Description string
	Public      bool
	AlbumID     int64
	ExpiresAt   time.Time
	TokenID     int64
	SessionID   int64
	Temporary   bool
	Tags        []string

	CameraMake, CameraModel, Lens string
	TakenAt                       time.Time
	GPS                           bool
	GPSLat, GPSLon                float64
	Orientation                   int
	XMP                           string
	MetaBytes                     int64
	OCRState                      string // "pending" or "skipped"
	ThumbState                    string

	PubFile, MetaFile string
}

// ErrCodeTaken is returned when the code already exists; callers draw a new one and retry.
var ErrCodeTaken = errors.New("code taken")

// Insert commits a new image row and moves its files into place.
func (s *Store) Insert(ctx context.Context, n NewImage) error {
	now := s.now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var album any
	if n.AlbumID > 0 {
		album = n.AlbumID
	}
	var tok, sess any
	if n.TokenID > 0 {
		tok = n.TokenID
	}
	if n.SessionID > 0 {
		sess = n.SessionID
	}
	var lat, lon any
	if n.GPS {
		lat, lon = n.GPSLat, n.GPSLon
	}
	if n.OCRState == "" {
		n.OCRState = "pending"
	}
	if n.ThumbState == "" {
		n.ThumbState = "pending"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO images (code, ext, mime, bytes, width, height, title, description, public,
		album_id, expires_at, token_id, session_id, temporary, camera_make, camera_model, lens, taken_at, gps_lat, gps_lon,
		orientation, xmp, meta_bytes, ocr_state, thumb_state, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		n.Code, n.Ext, n.MIME, n.Bytes, n.Width, n.Height, n.Title, n.Description, b2i(n.Public),
		album, unix(n.ExpiresAt), tok, sess, b2i(n.Temporary), n.CameraMake, n.CameraModel, n.Lens, unix(n.TakenAt),
		lat, lon, n.Orientation, n.XMP, n.MetaBytes, n.OCRState, n.ThumbState, now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed: images.code") {
			return ErrCodeTaken
		}
		return err
	}
	tags := cleanTags(n.Tags)
	for _, t := range tags {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO tags(code, tag) VALUES (?, ?)", n.Code, t); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO search(code, title, description, tags, ocr) VALUES (?,?,?,?, '')",
		n.Code, n.Title, n.Description, strings.Join(tags, " ")); err != nil {
		return err
	}
	moves := [][2]string{{n.PubFile, s.ImagePath(n.Code, n.Ext)}}
	if n.MetaFile != "" {
		moves = append(moves, [2]string{n.MetaFile, s.MetaPath(n.Code)})
	}
	for _, m := range moves {
		if err := os.MkdirAll(filepath.Dir(m[1]), 0o700); err != nil {
			return err
		}
		if err := os.Rename(m[0], m[1]); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		for _, m := range moves {
			os.Remove(m[1])
		}
		return err
	}
	return nil
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func cleanTags(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range in {
		t = NormTag(t)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

const imageCols = `i.code, i.ext, i.mime, i.bytes, i.width, i.height, i.title, i.description, i.public, i.starred,
	coalesce(i.album_id, 0), coalesce(a.name, ''), i.expires_at, i.trashed_at, coalesce(i.token_id, 0), coalesce(t.name, ''),
	coalesce(i.session_id, 0), i.temporary, i.camera_make, i.camera_model, i.lens, i.taken_at, i.gps_lat, i.gps_lon,
	i.orientation, i.xmp, i.meta_bytes, i.ocr_text, i.ocr_state, i.thumb_state, i.created_at, i.updated_at,
	coalesce((SELECT group_concat(tag, ' ') FROM (SELECT tag FROM tags WHERE code = i.code ORDER BY tag)), '')`

const imageFrom = ` FROM images i LEFT JOIN albums a ON a.id = i.album_id LEFT JOIN tokens t ON t.id = i.token_id`

func scanImage(sc interface{ Scan(...any) error }) (Image, error) {
	var im Image
	var pub, star, temp int
	var exp, trash, taken sql.NullInt64
	var lat, lon sql.NullFloat64
	var created, updated int64
	var tags string
	err := sc.Scan(&im.Code, &im.Ext, &im.MIME, &im.Bytes, &im.Width, &im.Height, &im.Title, &im.Description, &pub, &star,
		&im.AlbumID, &im.AlbumName, &exp, &trash, &im.TokenID, &im.Uploader, &im.SessionID, &temp, &im.CameraMake,
		&im.CameraModel, &im.Lens, &taken, &lat, &lon, &im.Orientation, &im.XMP, &im.MetaBytes, &im.OCRText, &im.OCRState,
		&im.ThumbState, &created, &updated, &tags)
	if err != nil {
		return im, err
	}
	im.Public, im.Starred, im.Temporary = pub == 1, star == 1, temp == 1
	im.ExpiresAt, im.TrashedAt, im.TakenAt = fromUnix(exp), fromUnix(trash), fromUnix(taken)
	if lat.Valid && lon.Valid {
		im.GPS, im.GPSLat, im.GPSLon = true, lat.Float64, lon.Float64
	}
	im.CreatedAt, im.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	if tags != "" {
		im.Tags = strings.Fields(tags)
	}
	return im, nil
}

// Get returns one image by code.
func (s *Store) Get(ctx context.Context, code string) (Image, error) {
	im, err := scanImage(s.db.QueryRowContext(ctx, "SELECT "+imageCols+imageFrom+" WHERE i.code = ?", code))
	if errors.Is(err, sql.ErrNoRows) {
		return im, ErrNotFound
	}
	return im, err
}

// Update describes changes to an image; nil fields are left alone.
type Update struct {
	Title       *string
	Description *string
	Public      *bool
	Starred     *bool
	AlbumID     *int64 // 0 removes from its album
	ExpiresAt   *time.Time
	SetTags     *[]string
	AddTags     []string
	RemoveTags  []string
}

// UpdateImage applies u to the image code.
func (s *Store) UpdateImage(ctx context.Context, code string, u Update) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM images WHERE code = ?", code).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}
	set := func(col string, v any) error {
		_, err := tx.ExecContext(ctx, "UPDATE images SET "+col+" = ?, updated_at = ? WHERE code = ?", v, s.now().Unix(), code)
		return err
	}
	if u.Title != nil {
		if err := set("title", limit(*u.Title, 200)); err != nil {
			return err
		}
	}
	if u.Description != nil {
		if err := set("description", limit(*u.Description, 2000)); err != nil {
			return err
		}
	}
	if u.Public != nil {
		if err := set("public", b2i(*u.Public)); err != nil {
			return err
		}
	}
	if u.Starred != nil {
		if err := set("starred", b2i(*u.Starred)); err != nil {
			return err
		}
	}
	if u.AlbumID != nil {
		var v any
		if *u.AlbumID > 0 {
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM albums WHERE id = ?", *u.AlbumID).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("%w: no such album", ErrInvalid)
			}
			v = *u.AlbumID
		}
		if err := set("album_id", v); err != nil {
			return err
		}
	}
	if u.ExpiresAt != nil {
		if err := set("expires_at", unix(*u.ExpiresAt)); err != nil {
			return err
		}
	}
	if u.SetTags != nil {
		if _, err := tx.ExecContext(ctx, "DELETE FROM tags WHERE code = ?", code); err != nil {
			return err
		}
		u.AddTags = append(u.AddTags, *u.SetTags...)
	}
	for _, t := range cleanTags(u.AddTags) {
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO tags(code, tag) VALUES (?, ?)", code, t); err != nil {
			return err
		}
	}
	for _, t := range cleanTags(u.RemoveTags) {
		if _, err := tx.ExecContext(ctx, "DELETE FROM tags WHERE code = ? AND tag = ?", code, t); err != nil {
			return err
		}
	}
	if err := reindex(ctx, tx, code); err != nil {
		return err
	}
	return tx.Commit()
}

func limit(s string, n int) string {
	s = strings.TrimSpace(s)
	if len([]rune(s)) > n {
		return string([]rune(s)[:n])
	}
	return s
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// reindex rewrites the image's search row from its current fields.
func reindex(ctx context.Context, q execer, code string) error {
	if _, err := q.ExecContext(ctx, "DELETE FROM search WHERE code = ?", code); err != nil {
		return err
	}
	_, err := q.ExecContext(ctx, `INSERT INTO search(code, title, description, tags, ocr)
		SELECT code, title, description, coalesce((SELECT group_concat(tag, ' ') FROM tags WHERE tags.code = images.code), ''), ocr_text
		FROM images WHERE code = ?`, code)
	return err
}

// Trash moves images to the Trash; their links stop at once.
func (s *Store) Trash(ctx context.Context, codes []string) (int, error) {
	return s.each(ctx, codes, "UPDATE images SET trashed_at = ?, updated_at = ? WHERE code = ? AND trashed_at IS NULL", true)
}

// Restore takes images out of the Trash.
func (s *Store) Restore(ctx context.Context, codes []string) (int, error) {
	return s.each(ctx, codes, "UPDATE images SET trashed_at = NULL, updated_at = ? WHERE code = ? AND trashed_at IS NOT NULL", false)
}

func (s *Store) each(ctx context.Context, codes []string, q string, twoTimes bool) (int, error) {
	n := 0
	now := s.now().Unix()
	for _, c := range codes {
		var r sql.Result
		var err error
		if twoTimes {
			r, err = s.db.ExecContext(ctx, q, now, now, c)
		} else {
			r, err = s.db.ExecContext(ctx, q, now, c)
		}
		if err != nil {
			return n, err
		}
		k, _ := r.RowsAffected()
		n += int(k)
	}
	return n, nil
}

// Delete permanently removes images and their files. Callers check permission first.
func (s *Store) Delete(ctx context.Context, codes []string) (int, error) {
	n := 0
	for _, c := range codes {
		im, err := s.Get(ctx, c)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return n, err
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return n, err
		}
		for _, q := range []string{"DELETE FROM search WHERE code = ?", "DELETE FROM images WHERE code = ?",
			"DELETE FROM views_daily WHERE code = ?", "DELETE FROM referrers_daily WHERE code = ?"} {
			if _, err := tx.ExecContext(ctx, q, c); err != nil {
				tx.Rollback()
				return n, err
			}
		}
		if err := tx.Commit(); err != nil {
			return n, err
		}
		for _, p := range []string{s.ImagePath(c, im.Ext), s.ThumbPath(c), s.MetaPath(c)} {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return n, err
			}
		}
		n++
	}
	return n, nil
}

// SetThumb records the thumbnail outcome.
func (s *Store) SetThumb(ctx context.Context, code, state string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE images SET thumb_state = ? WHERE code = ?", state, code)
	return err
}

// SetOCR records OCR text and its outcome and reindexes the image.
func (s *Store) SetOCR(ctx context.Context, code, text, state string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE images SET ocr_text = ?, ocr_state = ? WHERE code = ?", text, state, code); err != nil {
		return err
	}
	if err := reindex(ctx, tx, code); err != nil {
		return err
	}
	return tx.Commit()
}

// Pending lists codes whose column (thumb_state or ocr_state) is pending, oldest first.
func (s *Store) Pending(ctx context.Context, column string, max int) ([]Image, error) {
	if column != "thumb_state" && column != "ocr_state" {
		return nil, ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+imageCols+imageFrom+" WHERE i."+column+" = 'pending' ORDER BY i.created_at, i.code LIMIT ?", max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Image
	for rows.Next() {
		im, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, im)
	}
	return out, rows.Err()
}

// Usage is the disk space gambar uses, by kind.
type Usage struct {
	Images, Thumbs, Meta, Database int64
	Count, Trashed                 int
}

// DiskUsage sums the files on disk.
func (s *Store) DiskUsage(ctx context.Context) (Usage, error) {
	var u Usage
	sum := func(dir string) int64 {
		var n int64
		filepath.WalkDir(filepath.Join(s.Dir, dir), func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if info, err := d.Info(); err == nil {
					n += info.Size()
				}
			}
			return nil
		})
		return n
	}
	u.Images, u.Thumbs, u.Meta = sum("img"), sum("thumb"), sum("meta")
	for _, f := range []string{"gambar.db", "gambar.db-wal"} {
		if info, err := os.Stat(filepath.Join(s.Dir, f)); err == nil {
			u.Database += info.Size()
		}
	}
	err := s.db.QueryRowContext(ctx, "SELECT count(*), coalesce(sum(trashed_at IS NOT NULL), 0) FROM images").Scan(&u.Count, &u.Trashed)
	return u, err
}
