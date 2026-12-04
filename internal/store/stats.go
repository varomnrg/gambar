package store

import (
	"context"
	"time"
)

// Day is the UTC date string used by the daily view tables.
func Day(t time.Time) string { return t.UTC().Format("2006-01-02") }

// DayCount is one image's views on one day.
type DayCount struct {
	Day     string
	Views   int
	Uniques int
}

// AddViews adds counts for one image and day; refs maps referring domain to views.
func (s *Store) AddViews(ctx context.Context, code, day string, views, uniques int, refs map[string]int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO views_daily(code, day, views, uniques) VALUES (?, ?, ?, ?)
		ON CONFLICT(code, day) DO UPDATE SET views = views + excluded.views, uniques = uniques + excluded.uniques`,
		code, day, views, uniques); err != nil {
		return err
	}
	for d, n := range refs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO referrers_daily(code, day, domain, views) VALUES (?, ?, ?, ?)
			ON CONFLICT(code, day, domain) DO UPDATE SET views = views + excluded.views`, code, day, d, n); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Views returns an image's daily counts since a day (inclusive), oldest first.
func (s *Store) Views(ctx context.Context, code, since string) ([]DayCount, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT day, views, uniques FROM views_daily WHERE code = ? AND day >= ? ORDER BY day", code, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DayCount
	for rows.Next() {
		var d DayCount
		if err := rows.Scan(&d.Day, &d.Views, &d.Uniques); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Referrers returns referring domains and views since a day, most first.
func (s *Store) Referrers(ctx context.Context, code, since string) ([][2]any, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT domain, sum(views) v FROM referrers_daily WHERE code = ? AND day >= ?
		GROUP BY domain ORDER BY v DESC LIMIT 20`, code, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]any
	for rows.Next() {
		var d string
		var n int
		if err := rows.Scan(&d, &n); err != nil {
			return nil, err
		}
		out = append(out, [2]any{d, n})
	}
	return out, rows.Err()
}

// TotalViews returns views since a day for many images at once.
func (s *Store) TotalViews(ctx context.Context, since string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT code, sum(views) FROM views_daily WHERE day >= ? GROUP BY code", since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var c string
		var n int
		if err := rows.Scan(&c, &n); err != nil {
			return nil, err
		}
		out[c] = n
	}
	return out, rows.Err()
}
