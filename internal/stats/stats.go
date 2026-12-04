// Package stats counts image views without tracking anyone. Counts live in memory and are flushed
// into daily totals. The only visitor-derived value is an HMAC under a random key that is kept in
// memory and replaced at UTC midnight, so it never reaches disk and cannot link days.
package stats

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/varomnrg/gambar/internal/store"
)

// MaxDomains is how many referring domains one image tracks per day; the rest count as "other".
const MaxDomains = 20

const maxSeen = 200_000

// Bot and fetcher words. Chat-app preview fetchers are bots; GitHub's image proxy (camo) is counted
// as a fetch on purpose, because it is the only request an embedded image gets there.
var botWords = []string{"bot", "crawl", "spider", "facebookexternalhit", "slackbot", "telegrambot",
	"whatsapp", "discord", "curl", "wget", "python", "go-http-client"}

// IsBot reports whether the User-Agent looks like a bot.
func IsBot(ua string) bool {
	ua = strings.ToLower(ua)
	if strings.Contains(ua, "camo") {
		return false
	}
	for _, w := range botWords {
		if strings.Contains(ua, w) {
			return true
		}
	}
	return false
}

// Referrer returns the referring domain without "www.", or "" for direct or own-site.
func Referrer(ref string, own map[string]bool) string {
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	h := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	if h == "" || own[h] {
		return ""
	}
	return h
}

type tally struct {
	views, uniques int
	refs           map[string]int
}

// Counter is the in-memory counter in front of the store.
type Counter struct {
	st      *store.Store
	mu      sync.Mutex
	day     string
	key     []byte
	seen    map[string]struct{}
	domains map[string]map[string]struct{}
	tallies map[string]*tally
	own     map[string]bool
}

// New returns a counter for st; ownURLs are gambar's own sites (not counted as referrers).
func New(st *store.Store, ownURLs ...string) *Counter {
	c := &Counter{st: st, own: map[string]bool{}}
	for _, u := range ownURLs {
		if p, err := url.Parse(u); err == nil && p.Hostname() != "" {
			c.own[strings.TrimPrefix(strings.ToLower(p.Hostname()), "www.")] = true
		}
	}
	c.reset(store.Day(st.Now()))
	return c
}

func (c *Counter) reset(day string) {
	c.day = day
	c.key = make([]byte, 32)
	_, _ = rand.Read(c.key)
	c.seen = map[string]struct{}{}
	c.domains = map[string]map[string]struct{}{}
	c.tallies = map[string]*tally{}
}

type pending struct {
	day     string
	tallies map[string]*tally
}

func (c *Counter) takeLocked(now time.Time) pending {
	p := pending{day: c.day, tallies: c.tallies}
	c.tallies = map[string]*tally{}
	if d := store.Day(now); d != c.day {
		c.reset(d)
	}
	return p
}

// Record counts one public view of code. ip and ua only feed the in-memory hash.
func (c *Counter) Record(code, ip, ua, referer string) {
	if IsBot(ua) {
		return
	}
	now := c.st.Now()
	c.mu.Lock()
	var old pending
	if store.Day(now) != c.day {
		old = c.takeLocked(now)
	}
	t := c.tallies[code]
	if t == nil {
		t = &tally{refs: map[string]int{}}
		c.tallies[code] = t
	}
	t.views++
	m := hmac.New(sha256.New, c.key)
	m.Write([]byte(ip + "\x00" + ua + "\x00" + code))
	id := string(m.Sum(nil))
	if _, ok := c.seen[id]; !ok {
		if len(c.seen) < maxSeen {
			c.seen[id] = struct{}{}
		}
		t.uniques++
	}
	if d := Referrer(referer, c.own); d != "" {
		set := c.domains[code]
		if set == nil {
			set = map[string]struct{}{}
			c.domains[code] = set
		}
		if _, known := set[d]; !known {
			if len(set) >= MaxDomains {
				d = "other"
			} else {
				set[d] = struct{}{}
			}
		}
		t.refs[d]++
	}
	c.mu.Unlock()
	if len(old.tallies) > 0 {
		_ = c.write(context.Background(), old)
	}
}

func (c *Counter) write(ctx context.Context, p pending) error {
	var first error
	for code, t := range p.tallies {
		if err := c.st.AddViews(ctx, code, p.day, t.views, t.uniques, t.refs); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Flush writes the counts so far into the daily totals.
func (c *Counter) Flush(ctx context.Context) error {
	c.mu.Lock()
	p := c.takeLocked(c.st.Now())
	c.mu.Unlock()
	return c.write(ctx, p)
}

// Summary is an image's recent views.
type Summary struct {
	Views7, Views30     int
	Uniques7, Uniques30 int
	Referrers           [][2]any
}

// For flushes and returns code's last 7 and 30 days.
func (c *Counter) For(ctx context.Context, code string) (Summary, error) {
	if err := c.Flush(ctx); err != nil {
		return Summary{}, err
	}
	today := c.st.Now().UTC()
	from30 := store.Day(today.AddDate(0, 0, -29))
	from7 := store.Day(today.AddDate(0, 0, -6))
	rows, err := c.st.Views(ctx, code, from30)
	if err != nil {
		return Summary{}, err
	}
	var s Summary
	for _, r := range rows {
		s.Views30 += r.Views
		s.Uniques30 += r.Uniques
		if r.Day >= from7 {
			s.Views7 += r.Views
			s.Uniques7 += r.Uniques
		}
	}
	s.Referrers, err = c.st.Referrers(ctx, code, from30)
	return s, err
}

// Totals flushes and returns 30-day views per image.
func (c *Counter) Totals(ctx context.Context) (map[string]int, error) {
	if err := c.Flush(ctx); err != nil {
		return nil, err
	}
	return c.st.TotalViews(ctx, store.Day(c.st.Now().UTC().AddDate(0, 0, -29)))
}

// Run flushes every minute until ctx ends, then flushes once more.
func (c *Counter) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = c.Flush(context.Background())
			return
		case <-t.C:
			_ = c.Flush(ctx)
		}
	}
}
