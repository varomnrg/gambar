package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Filter selects images. Zero values mean "any".
type Filter struct {
	Query      string // full-text over title, description, tags and OCR; an exact code also matches
	AlbumID    int64
	SmartAlbum *Rule
	Tag        string
	Visibility string // "", "public", "private", "expired", "expiring"
	Trashed    bool   // true lists only the Trash; false hides it
	Starred    bool
	Uploader   string // token name, "me" for dashboard uploads
	Type       string // ext
	Limit      int
	Offset     int
}

// List returns matching images, starred first then newest, and the total count.
func (s *Store) List(ctx context.Context, f Filter) ([]Image, int, error) {
	where, args, err := s.whereFor(f)
	if err != nil {
		return nil, 0, err
	}
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*)"+imageFrom+" WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	order := " ORDER BY i.starred DESC, i.created_at DESC, i.code"
	if f.Trashed {
		order = " ORDER BY i.trashed_at DESC, i.code"
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+imageCols+imageFrom+" WHERE "+where+order+" LIMIT ? OFFSET ?",
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Image
	for rows.Next() {
		im, err := scanImage(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, im)
	}
	return out, total, rows.Err()
}

func (s *Store) whereFor(f Filter) (string, []any, error) {
	now := s.now().Unix()
	conds := []string{}
	args := []any{}
	if f.Trashed {
		conds = append(conds, "i.trashed_at IS NOT NULL")
	} else {
		conds = append(conds, "i.trashed_at IS NULL")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		if m := ftsQuery(q); m != "" {
			conds = append(conds, "(i.code = ? OR i.code IN (SELECT code FROM search WHERE search MATCH ?))")
			args = append(args, q, m)
		} else {
			conds = append(conds, "i.code = ?")
			args = append(args, q)
		}
	}
	if f.AlbumID > 0 {
		conds = append(conds, "i.album_id = ?")
		args = append(args, f.AlbumID)
	}
	if f.Tag != "" {
		conds = append(conds, "EXISTS (SELECT 1 FROM tags WHERE tags.code = i.code AND tags.tag = ?)")
		args = append(args, NormTag(f.Tag))
	}
	switch f.Visibility {
	case "public":
		conds = append(conds, "i.public = 1 AND (i.expires_at IS NULL OR i.expires_at > ?)")
		args = append(args, now)
	case "private":
		conds = append(conds, "(i.public = 0 OR i.expires_at <= ?)")
		args = append(args, now)
	case "expired":
		conds = append(conds, "i.expires_at <= ?")
		args = append(args, now)
	case "expiring":
		conds = append(conds, "i.expires_at > ?")
		args = append(args, now)
	case "":
	default:
		return "", nil, fmt.Errorf("%w: visibility", ErrInvalid)
	}
	if f.Starred {
		conds = append(conds, "i.starred = 1")
	}
	if f.Uploader == "me" {
		conds = append(conds, "i.token_id IS NULL")
	} else if f.Uploader != "" {
		conds = append(conds, "t.name = ?")
		args = append(args, f.Uploader)
	}
	if f.Type != "" {
		conds = append(conds, "i.ext = ?")
		args = append(args, f.Type)
	}
	if f.SmartAlbum != nil {
		w, a, err := s.compile(*f.SmartAlbum)
		if err != nil {
			return "", nil, err
		}
		conds = append(conds, w)
		args = append(args, a...)
	}
	return strings.Join(conds, " AND "), args, nil
}

// ftsQuery turns free text into an FTS5 query: each word as a quoted prefix term, all required.
func ftsQuery(q string) string {
	var terms []string
	for _, w := range strings.FieldsFunc(q, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		terms = append(terms, `"`+w+`"*`)
	}
	return strings.Join(terms, " ")
}

// Rule is a smart album: every condition must hold.
type Rule struct {
	All []Cond `json:"all"`
}

// Cond is one condition of a Rule.
type Cond struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// RuleFields lists each field and the operators it accepts; the dashboard and MCP use it.
var RuleFields = map[string][]string{
	"tag":      {"is", "is_not"},
	"uploaded": {"within_days", "before", "after"},
	"taken":    {"within_days", "before", "after"},
	"uploader": {"is", "is_not"},      // a token name, "me", or "agent" (any token)
	"public":   {"is"},                // "true" or "false" (effective: expired counts as private)
	"expires":  {"within_days", "is"}, // is: "never" or "expired"
	"starred":  {"is"},
	"type":     {"is", "is_not"},
	"size":     {"gt", "lt"},     // megabytes
	"album":    {"is", "is_not"}, // album name, or "none"
	"camera":   {"is", "contains"},
	"has_gps":  {"is"},
}

// ParseRule decodes and validates a rule.
func ParseRule(js string) (Rule, error) {
	var r Rule
	if err := json.Unmarshal([]byte(js), &r); err != nil {
		return r, fmt.Errorf("%w: rule is not JSON", ErrInvalid)
	}
	return r, r.Validate()
}

// Validate checks every condition's field, operator and value.
func (r Rule) Validate() error {
	if len(r.All) == 0 || len(r.All) > 12 {
		return fmt.Errorf("%w: a rule needs 1 to 12 conditions", ErrInvalid)
	}
	for _, c := range r.All {
		ops, ok := RuleFields[c.Field]
		if !ok {
			return fmt.Errorf("%w: unknown field %q", ErrInvalid, c.Field)
		}
		if !contains(ops, c.Op) {
			return fmt.Errorf("%w: field %q takes %s", ErrInvalid, c.Field, strings.Join(ops, ", "))
		}
		if strings.TrimSpace(c.Value) == "" {
			return fmt.Errorf("%w: field %q needs a value", ErrInvalid, c.Field)
		}
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func parseBool(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "true", "yes", "1":
		return true, nil
	case "false", "no", "0":
		return false, nil
	}
	return false, fmt.Errorf("%w: %q is not true or false", ErrInvalid, v)
}

func parseDate(v string) (int64, error) {
	t, err := time.Parse("2006-01-02", v)
	if err != nil {
		return 0, fmt.Errorf("%w: date %q must be YYYY-MM-DD", ErrInvalid, v)
	}
	return t.Unix(), nil
}

// compile turns a validated rule into a parameterised SQL condition over images i, tokens t, albums a.
func (s *Store) compile(r Rule) (string, []any, error) {
	if err := r.Validate(); err != nil {
		return "", nil, err
	}
	now := s.now()
	var parts []string
	var args []any
	add := func(sql string, a ...any) { parts = append(parts, sql); args = append(args, a...) }
	for _, c := range r.All {
		v := strings.TrimSpace(c.Value)
		switch c.Field {
		case "tag":
			q := "EXISTS (SELECT 1 FROM tags WHERE tags.code = i.code AND tags.tag = ?)"
			if c.Op == "is_not" {
				q = "NOT " + q
			}
			add(q, NormTag(v))
		case "uploaded", "taken":
			col := "i.created_at"
			if c.Field == "taken" {
				col = "i.taken_at"
			}
			switch c.Op {
			case "within_days":
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 {
					return "", nil, fmt.Errorf("%w: days must be a number", ErrInvalid)
				}
				add(col+" >= ?", now.Add(-time.Duration(n)*24*time.Hour).Unix())
			case "before", "after":
				d, err := parseDate(v)
				if err != nil {
					return "", nil, err
				}
				if c.Op == "before" {
					add(col+" < ?", d)
				} else {
					add(col+" >= ?", d+86400)
				}
			}
		case "uploader":
			var q string
			var a []any
			switch v {
			case "me":
				q = "i.token_id IS NULL"
			case "agent":
				q = "i.token_id IS NOT NULL"
			default:
				q, a = "coalesce(t.name, '') = ?", []any{v}
			}
			if c.Op == "is_not" {
				q = "NOT (" + q + ")"
			}
			add(q, a...)
		case "public":
			b, err := parseBool(v)
			if err != nil {
				return "", nil, err
			}
			if b {
				add("(i.public = 1 AND (i.expires_at IS NULL OR i.expires_at > ?))", now.Unix())
			} else {
				add("(i.public = 0 OR i.expires_at <= ?)", now.Unix())
			}
		case "expires":
			if c.Op == "within_days" {
				n, err := strconv.Atoi(v)
				if err != nil || n < 0 {
					return "", nil, fmt.Errorf("%w: days must be a number", ErrInvalid)
				}
				add("(i.expires_at > ? AND i.expires_at <= ?)", now.Unix(), now.Add(time.Duration(n)*24*time.Hour).Unix())
			} else if v == "never" {
				add("i.expires_at IS NULL")
			} else if v == "expired" {
				add("i.expires_at <= ?", now.Unix())
			} else {
				return "", nil, fmt.Errorf("%w: expires is never or expired", ErrInvalid)
			}
		case "starred", "has_gps":
			b, err := parseBool(v)
			if err != nil {
				return "", nil, err
			}
			if c.Field == "starred" {
				add("i.starred = ?", b2i(b))
			} else if b {
				add("i.gps_lat IS NOT NULL")
			} else {
				add("i.gps_lat IS NULL")
			}
		case "type":
			q := "i.ext = ?"
			if c.Op == "is_not" {
				q = "i.ext <> ?"
			}
			add(q, strings.ToLower(strings.TrimPrefix(v, ".")))
		case "size":
			mb, err := strconv.ParseFloat(v, 64)
			if err != nil || mb < 0 {
				return "", nil, fmt.Errorf("%w: size is megabytes", ErrInvalid)
			}
			op := ">"
			if c.Op == "lt" {
				op = "<"
			}
			add("i.bytes "+op+" ?", int64(mb*1024*1024))
		case "album":
			var q string
			var a []any
			if strings.EqualFold(v, "none") {
				q = "i.album_id IS NULL"
			} else {
				q, a = "coalesce(a.name, '') = ?", []any{v}
			}
			if c.Op == "is_not" {
				q = "NOT (" + q + ")"
			}
			add(q, a...)
		case "camera":
			if c.Op == "is" {
				add("(lower(i.camera_model) = lower(?) OR lower(trim(i.camera_make || ' ' || i.camera_model)) = lower(?))", v, v)
			} else {
				add("lower(i.camera_make || ' ' || i.camera_model) LIKE ? ESCAPE '\\'", "%"+likeEscape(strings.ToLower(v))+"%")
			}
		}
	}
	return "(" + strings.Join(parts, " AND ") + ")", args, nil
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
