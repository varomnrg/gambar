package store

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var ctx = context.Background()

// put inserts an image row with a dummy file and returns its code.
func put(t *testing.T, s *Store, n NewImage) string {
	t.Helper()
	f, err := os.CreateTemp(s.TempDir(), "pub-*")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("x")
	f.Close()
	n.PubFile = f.Name()
	if n.Ext == "" {
		n.Ext, n.MIME = "png", "image/png"
	}
	if err := s.Insert(ctx, n); err != nil {
		t.Fatal(err)
	}
	return n.Code
}

func codes(list []Image) []string {
	var out []string
	for _, i := range list {
		out = append(out, i.Code)
	}
	sort.Strings(out)
	return out
}

func eq(t *testing.T, what string, got, want []string) {
	t.Helper()
	sort.Strings(want)
	if len(got) != len(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: got %v, want %v", what, got, want)
		}
	}
}

func TestInsertGetDelete(t *testing.T) {
	s := open(t)
	c := put(t, s, NewImage{Code: "AbcdefG1234", Title: "Network map", Tags: []string{"Infra", "infra", "two words"}, Public: true})
	im, err := s.Get(ctx, c)
	if err != nil || im.Title != "Network map" || !im.Public || len(im.Tags) != 2 || im.Tags[0] != "infra" || im.Tags[1] != "two-words" {
		t.Fatalf("get: %+v %v", im, err)
	}
	if _, err := os.Stat(s.ImagePath(c, "png")); err != nil {
		t.Fatal("file not moved into place")
	}
	if err := s.Insert(ctx, NewImage{Code: c, Ext: "png", MIME: "image/png", PubFile: filepath.Join(s.TempDir(), "none")}); err != ErrCodeTaken {
		t.Fatalf("duplicate code: %v", err)
	}
	if n, err := s.Delete(ctx, []string{c}); n != 1 || err != nil {
		t.Fatalf("delete: %d %v", n, err)
	}
	if _, err := os.Stat(s.ImagePath(c, "png")); !os.IsNotExist(err) {
		t.Fatal("file kept after delete")
	}
	if _, err := s.Get(ctx, c); err != ErrNotFound {
		t.Fatal("row kept after delete")
	}
}

func TestSearchAndExpiry(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	a := put(t, s, NewImage{Code: "Aaaaaaa0001", Title: "Rate limiter diagram", Public: true})
	b := put(t, s, NewImage{Code: "Bbbbbbb0002", Description: "terminal", Public: true, ExpiresAt: now.Add(time.Hour)})
	if err := s.SetOCR(ctx, b, "connection refused on port 5432", "done"); err != nil {
		t.Fatal(err)
	}
	l, _, _ := s.List(ctx, Filter{Query: "refused"})
	eq(t, "ocr search", codes(l), []string{b})
	l, _, _ = s.List(ctx, Filter{Query: "limit"})
	eq(t, "prefix search", codes(l), []string{a})
	l, _, _ = s.List(ctx, Filter{Query: a})
	eq(t, "code search", codes(l), []string{a})

	im, _ := s.Get(ctx, b)
	if !im.Served(now) {
		t.Fatal("should be served before expiry")
	}
	now = now.Add(2 * time.Hour)
	im, _ = s.Get(ctx, b)
	if im.Served(now) || !im.Expired(now) {
		t.Fatal("expiry is evaluated on read")
	}
	l, _, _ = s.List(ctx, Filter{Visibility: "expired"})
	eq(t, "expired", codes(l), []string{b})
	l, _, _ = s.List(ctx, Filter{Visibility: "public"})
	eq(t, "public", codes(l), []string{a})

	s.Trash(ctx, []string{a})
	l, _, _ = s.List(ctx, Filter{})
	eq(t, "trash hidden", codes(l), []string{b})
	l, _, _ = s.List(ctx, Filter{Trashed: true})
	eq(t, "trash list", codes(l), []string{a})
	im, _ = s.Get(ctx, a)
	if im.Served(now) {
		t.Fatal("trashed image served")
	}
	s.Restore(ctx, []string{a})
	im, _ = s.Get(ctx, a)
	if !im.Served(now) {
		t.Fatal("restore")
	}
}

// LAB-91-P7: each smart-album field and operator selects exactly the expected images.
func TestSmartRules(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now.Add(-10 * 24 * time.Hour) })
	tok, _, _ := s.CreateToken(ctx, "pi on build server")
	alb, _ := s.CreateAlbum(ctx, "Bromo")
	old := put(t, s, NewImage{Code: "Oldaaaa0001", Ext: "jpg", MIME: "image/jpeg", Bytes: 6 << 20, Public: true, AlbumID: alb.ID,
		CameraMake: "Apple", CameraModel: "iPhone 15", GPS: true, GPSLat: -7.9, GPSLon: 112.9,
		TakenAt: time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC), Tags: []string{"trip"}})
	s.SetClock(func() time.Time { return now })
	shot := put(t, s, NewImage{Code: "Shotaaa0002", Bytes: 300 << 10, Public: true, TokenID: tok.ID, Tags: []string{"screenshot", "asah"},
		ExpiresAt: now.Add(2 * 24 * time.Hour)})
	priv := put(t, s, NewImage{Code: "Privaaa0003", Ext: "gif", MIME: "image/gif", Bytes: 1 << 20, Public: false})
	gone := put(t, s, NewImage{Code: "Goneaaa0004", Public: true, ExpiresAt: now.Add(time.Hour)})
	s.UpdateImage(ctx, priv, Update{Starred: ptr(true)})
	s.SetClock(func() time.Time { return now.Add(2 * time.Hour) }) // gone has expired now

	cases := []struct {
		conds []Cond
		want  []string
	}{
		{[]Cond{{"tag", "is", "screenshot"}}, []string{shot}},
		{[]Cond{{"tag", "is_not", "screenshot"}}, []string{old, priv, gone}},
		{[]Cond{{"uploaded", "within_days", "3"}}, []string{shot, priv, gone}},
		{[]Cond{{"uploaded", "before", "2026-11-30"}}, []string{old}},
		{[]Cond{{"uploaded", "after", "2026-12-03"}}, []string{shot, priv, gone}},
		{[]Cond{{"taken", "before", "2026-11-02"}}, []string{old}},
		{[]Cond{{"taken", "within_days", "60"}}, []string{old}},
		{[]Cond{{"uploader", "is", "pi on build server"}}, []string{shot}},
		{[]Cond{{"uploader", "is", "agent"}}, []string{shot}},
		{[]Cond{{"uploader", "is", "me"}}, []string{old, priv, gone}},
		{[]Cond{{"uploader", "is_not", "agent"}}, []string{old, priv, gone}},
		{[]Cond{{"public", "is", "true"}}, []string{old, shot}},
		{[]Cond{{"public", "is", "false"}}, []string{priv, gone}},
		{[]Cond{{"expires", "is", "never"}}, []string{old, priv}},
		{[]Cond{{"expires", "is", "expired"}}, []string{gone}},
		{[]Cond{{"expires", "within_days", "3"}}, []string{shot}},
		{[]Cond{{"starred", "is", "true"}}, []string{priv}},
		{[]Cond{{"type", "is", "jpg"}}, []string{old}},
		{[]Cond{{"type", "is_not", "png"}}, []string{old, priv}},
		{[]Cond{{"size", "gt", "5"}}, []string{old}},
		{[]Cond{{"size", "lt", "0.5"}}, []string{shot, gone}},
		{[]Cond{{"album", "is", "Bromo"}}, []string{old}},
		{[]Cond{{"album", "is", "none"}}, []string{shot, priv, gone}},
		{[]Cond{{"album", "is_not", "Bromo"}}, []string{shot, priv, gone}},
		{[]Cond{{"camera", "is", "iPhone 15"}}, []string{old}},
		{[]Cond{{"camera", "contains", "iphone"}}, []string{old}},
		{[]Cond{{"has_gps", "is", "true"}}, []string{old}},
		{[]Cond{{"has_gps", "is", "true"}, {"public", "is", "true"}}, []string{old}},
		{[]Cond{{"public", "is", "true"}, {"tag", "is", "asah"}, {"uploader", "is", "agent"}}, []string{shot}},
	}
	for _, c := range cases {
		r := Rule{All: c.conds}
		l, _, err := s.List(ctx, Filter{SmartAlbum: &r})
		if err != nil {
			t.Fatalf("%v: %v", c.conds, err)
		}
		eq(t, c.conds[0].Field+" "+c.conds[0].Op+" "+c.conds[0].Value, codes(l), c.want)
	}
	for _, bad := range []string{`{"all":[]}`, `{"all":[{"field":"nope","op":"is","value":"x"}]}`,
		`{"all":[{"field":"tag","op":"gt","value":"x"}]}`, `{"all":[{"field":"tag","op":"is","value":""}]}`, `nope`} {
		if _, err := ParseRule(bad); err == nil {
			t.Errorf("rule %s accepted", bad)
		}
	}
	if _, err := s.SaveSmartAlbum(ctx, "Bad date", Rule{All: []Cond{{"taken", "before", "yesterday"}}}); err == nil {
		t.Error("bad date saved")
	}
	sa, err := s.SaveSmartAlbum(ctx, "Location check", Rule{All: []Cond{{"has_gps", "is", "true"}, {"public", "is", "true"}}})
	if err != nil || sa.ID == 0 {
		t.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }

// LAB-91-P5 (store side): an agent may permanently delete only temporary images from its own sessions.
func TestDeleteScope(t *testing.T) {
	s := open(t)
	a, _, _ := s.CreateToken(ctx, "agent a")
	b, _, _ := s.CreateToken(ctx, "agent b")
	sa, _, _ := s.CreateSession(ctx, a.ID, 10, SessionDefaults{Public: true}, true)
	sk, _, _ := s.CreateSession(ctx, a.ID, 10, SessionDefaults{Public: true}, false)
	sb, _, _ := s.CreateSession(ctx, b.ID, 10, SessionDefaults{Public: true}, true)
	mine := put(t, s, NewImage{Code: "Mineaaa0001", TokenID: a.ID, SessionID: sa.ID, Temporary: true})
	kept := put(t, s, NewImage{Code: "Keptaaa0002", TokenID: a.ID, SessionID: sk.ID})
	other := put(t, s, NewImage{Code: "Otheraa0003", TokenID: b.ID, SessionID: sb.ID, Temporary: true})
	direct := put(t, s, NewImage{Code: "Directa0004", TokenID: a.ID})
	timothy := put(t, s, NewImage{Code: "Timothy0005"})
	for code, want := range map[string]bool{mine: true, kept: false, other: false, direct: false, timothy: false} {
		ok, err := s.DeletableBy(ctx, code, a.ID)
		if err != nil || ok != want {
			t.Errorf("%s deletable by a: %v, want %v (%v)", code, ok, want, err)
		}
	}
}

func TestSessions(t *testing.T) {
	s := open(t)
	now := time.Now()
	s.SetClock(func() time.Time { return now })
	tok, _, _ := s.CreateToken(ctx, "pi")
	se, secret, err := s.CreateSession(ctx, tok.ID, 2, SessionDefaults{Public: true, Tags: []string{"e2e"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.OpenSession(ctx, secret)
	if err != nil || got.ID != se.ID || got.Defaults.Tags[0] != "e2e" || !got.Temporary {
		t.Fatalf("open: %+v %v", got, err)
	}
	if s.TakeSlot(ctx, se.ID) != nil || s.TakeSlot(ctx, se.ID) != nil {
		t.Fatal("two slots")
	}
	if s.TakeSlot(ctx, se.ID) != ErrSessionFull {
		t.Fatal("third slot")
	}
	if _, err := s.OpenSession(ctx, "wrong"); err != ErrNotFound {
		t.Fatal("wrong secret")
	}
	now = now.Add(SessionTTL + time.Second)
	if _, err := s.OpenSession(ctx, secret); err != ErrNotFound {
		t.Fatal("expired session")
	}
	now = now.Add(-SessionTTL)
	s.RevokeToken(ctx, tok.ID)
	if _, err := s.OpenSession(ctx, secret); err != ErrNotFound {
		t.Fatal("session of a revoked token")
	}
}

func TestTokens(t *testing.T) {
	s := open(t)
	tk, v, err := s.CreateToken(ctx, "Claude on Mac")
	if err != nil || len(v) != 43 {
		t.Fatal(err, len(v))
	}
	if got, err := s.Authenticate(ctx, v); err != nil || got.ID != tk.ID {
		t.Fatal("auth", err)
	}
	if _, _, err := s.CreateToken(ctx, "Claude on Mac"); err != ErrConflict {
		t.Fatal("duplicate name")
	}
	s.RevokeToken(ctx, tk.ID)
	if _, err := s.Authenticate(ctx, v); err != ErrNotFound {
		t.Fatal("revoked token works")
	}
	if err := s.SeedToken(ctx, "operator", "x0123456789012345678901234567890123"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, "x0123456789012345678901234567890123"); err != nil {
		t.Fatal("seeded token")
	}
}
