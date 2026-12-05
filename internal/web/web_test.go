package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/varomnrg/gambar/internal/config"
	"github.com/varomnrg/gambar/internal/core"
	"github.com/varomnrg/gambar/internal/stats"
	"github.com/varomnrg/gambar/internal/store"
)

type env struct {
	app     *core.App
	pub     *httptest.Server
	priv    *httptest.Server
	tokenID int64
	now     time.Time
	mu      sync.Mutex
}

func (e *env) clock() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }
func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{now: time.Now().UTC().Truncate(time.Second)}
	st.SetClock(e.clock)
	cfg := config.Config{MaxImageBytes: 15 << 20, CodeLetters: 6}
	e.app = &core.App{Cfg: cfg, St: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Stats: stats.New(st)}
	srv := New(e.app)
	e.pub = httptest.NewServer(srv.Public())
	e.priv = httptest.NewServer(srv.Private())
	t.Cleanup(e.pub.Close)
	t.Cleanup(e.priv.Close)
	e.app.Cfg.PublicBaseURL, e.app.Cfg.PrivateBaseURL = e.pub.URL, e.priv.URL
	tok, _, err := st.CreateToken(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	e.tokenID = tok.ID
	return e
}

func pngBytes(t testing.TB, w, h int, seed byte) []byte {
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := range im.Pix {
		im.Pix[i] = byte(i)*7 ^ seed
	}
	im.Set(0, 0, color.NRGBA{seed, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	// Add a tEXt chunk before IEND so there is metadata to strip.
	d := b.Bytes()
	iend := len(d) - 12
	text := []byte("Comment\x00secret-note")
	var c bytes.Buffer
	c.Write([]byte{0, 0, 0, byte(len(text))})
	c.WriteString("tEXt")
	c.Write(text)
	c.Write([]byte{0, 0, 0, 0}) // CRC is not checked by the filter
	return append(append(append([]byte{}, d[:iend]...), c.Bytes()...), d[iend:]...)
}

func (e *env) upload(t *testing.T, o core.UploadOpts) store.Image {
	t.Helper()
	im, err := e.app.Upload(context.Background(), bytes.NewReader(pngBytes(t, 8, 8, 1)), o)
	if err != nil {
		t.Fatal(err)
	}
	return im
}

func get(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	r, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	return r, b
}

// LAB-91-P3: the public router serves an image only when it is public, not trashed and not expired;
// every other path is 404 and no dashboard route exists there.
func TestPublicRouter(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	pub := e.upload(t, core.UploadOpts{Public: true})
	priv := e.upload(t, core.UploadOpts{Public: false})
	exp := e.upload(t, core.UploadOpts{Public: true, ExpiresAt: e.clock().Add(time.Hour)})
	tr := e.upload(t, core.UploadOpts{Public: true})
	e.app.St.Trash(ctx, []string{tr.Code})

	r, body := get(t, e.pub.URL+"/"+pub.Filename())
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("public file: %d %s", r.StatusCode, r.Header.Get("Content-Type"))
	}
	for k, v := range map[string]string{"Cache-Control": "public, max-age=300", "X-Content-Type-Options": "nosniff",
		"Cross-Origin-Resource-Policy": "cross-origin"} {
		if r.Header.Get(k) != v {
			t.Errorf("header %s = %q", k, r.Header.Get(k))
		}
	}
	if !strings.HasPrefix(r.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Error("CSP")
	}
	if bytes.Contains(body, []byte("secret-note")) {
		t.Error("PNG text chunk served publicly")
	}
	if r, _ := get(t, e.pub.URL+"/"+exp.Filename()); r.StatusCode != 200 {
		t.Error("not yet expired should serve")
	}
	e.advance(2 * time.Hour)
	paths := []string{
		"/" + priv.Filename(), "/" + exp.Filename(), "/" + tr.Filename(),
		"/" + pub.Code + ".jpg", "/" + pub.Code, "/" + swapCase(pub.Code) + ".png",
		"/images", "/images/" + pub.Code, "/albums", "/trash", "/connect", "/settings",
		"/thumb/" + pub.Code + ".jpg", "/file/" + pub.Filename(), "/original/" + pub.Code, "/static/app.js",
	}
	for _, p := range paths {
		if r, _ := get(t, e.pub.URL+p); r.StatusCode != 404 {
			t.Errorf("%s: %d, want 404", p, r.StatusCode)
		}
	}
	for _, p := range []string{"/upload", "/bulk", "/tokens", "/trash/empty", "/images/" + pub.Code} {
		r, err := http.Post(e.pub.URL+p, "application/x-www-form-urlencoded", strings.NewReader("action=delete"))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != 404 && r.StatusCode != 405 {
			t.Errorf("POST %s on public: %d", p, r.StatusCode)
		}
	}
	if _, err := e.app.St.Get(ctx, pub.Code); err != nil {
		t.Fatal("public POST changed state")
	}
	// Guess slowing: after many misses an address is told to slow down.
	var last int
	for i := 0; i < 40; i++ {
		r, _ := get(t, e.pub.URL+"/Zzzzzzz000"+fmt.Sprint(i%10)+".png")
		last = r.StatusCode
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("guess slowing: %d", last)
	}
}

// The dashboard refuses cross-site posts and accepts the browser's own: including Chromium's
// "Origin: null" form posts, which are recognised by Sec-Fetch-Site.
// swapCase flips every letter's case, so the result never equals a code (strings.ToLower would,
// when the random code happens to be all lower case).
func swapCase(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 32
		case r >= 'A' && r <= 'Z':
			return r + 32
		}
		return r
	}, s)
}

func TestPrivateOriginCheck(t *testing.T) {
	e := newEnv(t)
	im := e.upload(t, core.UploadOpts{Public: true})
	post := func(h map[string]string) int {
		req, _ := http.NewRequest("POST", e.priv.URL+"/images/"+im.Code, strings.NewReader("action=star"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range h {
			req.Header.Set(k, v)
		}
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		r, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	refused := []map[string]string{
		{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"},
		{"Sec-Fetch-Site": "same-site", "Origin": "https://other.atlas.example"},
		{"Origin": "https://evil.example"},
	}
	for _, h := range refused {
		if c := post(h); c != 403 {
			t.Errorf("%v: %d, want 403", h, c)
		}
	}
	if got, _ := e.app.St.Get(context.Background(), im.Code); got.Starred {
		t.Fatal("a refused request changed state")
	}
	accepted := []map[string]string{
		{"Sec-Fetch-Site": "same-origin", "Origin": "null"}, // Chromium form post under a no-referrer policy
		{"Sec-Fetch-Site": "same-origin", "Origin": e.priv.URL},
		{"Origin": e.priv.URL}, // older browser
		{},                     // not a browser (curl)
	}
	for _, h := range accepted {
		if c := post(h); c != http.StatusSeeOther {
			t.Errorf("%v: %d, want 303", h, c)
		}
	}
}

// Browsers send "Origin: null" on same-site form posts under Referrer-Policy no-referrer, which the
// cross-site check refuses; gambar's pages must let their forms carry their origin.
func TestFormsKeepTheirOrigin(t *testing.T) {
	e := newEnv(t)
	if _, b := get(t, e.priv.URL+"/images"); bytes.Contains(b, []byte(`name="referrer"`)) {
		t.Fatal("a referrer meta tag overrides the header")
	}
	for _, base := range []string{e.priv.URL + "/images", e.pub.URL + "/"} {
		if r, _ := get(t, base); r.Header.Get("Referrer-Policy") != "same-origin" {
			t.Fatalf("%s Referrer-Policy %q", base, r.Header.Get("Referrer-Policy"))
		}
	}
}

// The agent guide is public on both sites, carries this server's addresses and never a token; the
// Connect page's setup prompt points at it and includes a token only right after it is created.
func TestAgentGuideAndPrompt(t *testing.T) {
	e := newEnv(t)
	for _, base := range []string{e.pub.URL, e.priv.URL} {
		r, b := get(t, base+AgentGuidePath)
		if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/markdown") {
			t.Fatalf("%s guide: %d %s", base, r.StatusCode, r.Header.Get("Content-Type"))
		}
		for _, want := range []string{e.pub.URL + "/mcp", e.priv.URL + "/connect", "create_upload_session", "Authorization: Bearer <token>"} {
			if !bytes.Contains(b, []byte(want)) {
				t.Errorf("%s guide lacks %q", base, want)
			}
		}
	}
	_, page := get(t, e.priv.URL+"/connect")
	prompt := "Read " + e.pub.URL + AgentGuidePath + " and set up the gambar MCP server for me."
	if !bytes.Contains(page, []byte(prompt)) || bytes.Contains(page, []byte("Use this token")) {
		t.Fatal("connect page prompt")
	}
	req, _ := http.NewRequest("POST", e.priv.URL+"/tokens", strings.NewReader("name=Claude+on+Mac"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if !bytes.Contains(b, []byte(prompt+" Use this token: ")) || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("prompt with the new token")
	}
}

func TestPrivatePages(t *testing.T) {
	e := newEnv(t)
	im := e.upload(t, core.UploadOpts{Public: true, Tags: []string{"asah"}})
	for _, p := range []string{"/images", "/images?view=list&q=x", "/images/" + im.Code, "/albums", "/albums/smart/new",
		"/trash", "/connect", "/settings", "/file/" + im.Filename(), "/original/" + im.Code, "/healthz", RupaPath + "rupa.css", "/static/app.css"} {
		if r, b := get(t, e.priv.URL+p); r.StatusCode != 200 {
			t.Errorf("%s: %d %s", p, r.StatusCode, b)
		}
	}
	if r, _ := get(t, e.priv.URL+"/images/Nopeeee0000"); r.StatusCode != 404 {
		t.Error("unknown image page")
	}
}

// multipartBody streams the parts through a pipe, as curl does, so the client holds no whole body.
func multipartBody(t testing.TB, files map[string][]byte, order []string) (io.Reader, string) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		for _, name := range order {
			w, err := mw.CreateFormFile("file", name)
			if err != nil {
				pw.CloseWithError(err)
				return
			}
			if _, err := w.Write(files[name]); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		pw.CloseWithError(mw.Close())
	}()
	return pr, mw.FormDataContentType()
}

func TestDashboardUpload(t *testing.T) {
	e := newEnv(t)
	body, ct := multipartBody(t, map[string][]byte{"a.png": pngBytes(t, 4, 4, 2)}, []string{"a.png"})
	req, _ := http.NewRequest("POST", e.priv.URL+"/upload", body)
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Origin", e.priv.URL)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var res struct{ Images []UploadResult }
	json.NewDecoder(r.Body).Decode(&res)
	r.Body.Close()
	if len(res.Images) != 1 || res.Images[0].Error != "" || res.Images[0].Code == "" {
		t.Fatalf("%+v", res)
	}
	im, _ := e.app.St.Get(context.Background(), res.Images[0].Code)
	if !im.Public || im.TokenID != 0 || im.Title != "a" {
		t.Errorf("dashboard upload defaults: %+v", im)
	}
}

func (e *env) session(t testing.TB, max int, temporary bool) string {
	_, secret, err := e.app.St.CreateSession(context.Background(), e.tokenID, max, store.SessionDefaults{Public: true, Tags: []string{"batch"}}, temporary)
	if err != nil {
		t.Fatal(err)
	}
	return e.pub.URL + "/u/" + secret
}

func postFiles(t testing.TB, url string, files map[string][]byte, order []string) (int, []UploadResult) {
	body, ct := multipartBody(t, files, order)
	r, err := http.Post(url, ct, body)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var res struct{ Images []UploadResult }
	json.NewDecoder(r.Body).Decode(&res)
	return r.StatusCode, res.Images
}

func TestUploadSession(t *testing.T) {
	e := newEnv(t)
	u := e.session(t, 4, true)
	files := map[string][]byte{"a.png": pngBytes(t, 4, 4, 1), "bad.txt": []byte("hello, not an image"), "c.png": pngBytes(t, 4, 4, 3)}
	code, res := postFiles(t, u, files, []string{"a.png", "bad.txt", "c.png"})
	if code != 200 || len(res) != 3 {
		t.Fatalf("%d %+v", code, res)
	}
	if res[0].Name != "a.png" || res[0].Code == "" || res[1].Error != "unsupported_type" || res[2].Name != "c.png" || res[2].Code == "" {
		t.Fatalf("order or outcome: %+v", res)
	}
	im, _ := e.app.St.Get(context.Background(), res[0].Code)
	if !im.Temporary || im.TokenID != e.tokenID || len(im.Tags) != 1 || im.Tags[0] != "batch" || im.Title != "a" {
		t.Errorf("session defaults not applied: %+v", im)
	}
	// The refused file returned its slot: 2 used, 2 left.
	_, res = postFiles(t, u, map[string][]byte{"d.png": pngBytes(t, 4, 4, 4), "e.png": pngBytes(t, 4, 4, 5), "f.png": pngBytes(t, 4, 4, 6)}, []string{"d.png", "e.png", "f.png"})
	if res[0].Code == "" || res[1].Code == "" || res[2].Error != "session_full" {
		t.Fatalf("max_files: %+v", res)
	}
	r, _ := http.Post(e.pub.URL+"/u/not-a-session", "multipart/form-data; boundary=x", strings.NewReader("--x--"))
	if r.StatusCode != 401 {
		t.Errorf("wrong session: %d", r.StatusCode)
	}
	u2 := e.session(t, 5, false)
	e.advance(store.SessionTTL + time.Minute)
	if code, _ := postFiles(t, u2, map[string][]byte{"g.png": pngBytes(t, 4, 4, 7)}, []string{"g.png"}); code != 401 {
		t.Errorf("expired session: %d", code)
	}
}

// LAB-91-P6: 270 × 500 KB through sessions in parallel completes under 30 s and memory stays flat.
func TestSessionThroughput(t *testing.T) {
	if testing.Short() {
		t.Skip("throughput")
	}
	e := newEnv(t)
	u := e.session(t, 300, true)
	// A ~500 KB PNG: noisy pixels do not compress.
	im := image.NewNRGBA(image.Rect(0, 0, 360, 360))
	rnd := rand.New(rand.NewPCG(1, 2))
	for i := range im.Pix {
		im.Pix[i] = byte(rnd.Uint32())
	}
	var b bytes.Buffer
	png.Encode(&b, im)
	file := b.Bytes()
	if len(file) < 400<<10 {
		t.Fatalf("fixture only %d bytes", len(file))
	}
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak uint64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				runtime.ReadMemStats(&m)
				if m.HeapInuse > peak {
					peak = m.HeapInuse
				}
			}
		}
	}()
	start := time.Now()
	jobs := make(chan int)
	var ok, bad int
	var mu sync.Mutex
	var workers sync.WaitGroup
	for w := 0; w < 8; w++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for batch := range jobs {
				files, order := map[string][]byte{}, []string{}
				for i := 0; i < 10; i++ {
					n := fmt.Sprintf("s%03d.png", batch*10+i)
					files[n], order = file, append(order, n)
				}
				_, res := postFiles(t, u, files, order)
				mu.Lock()
				for _, r := range res {
					if r.Code != "" {
						ok++
					} else {
						bad++
					}
				}
				mu.Unlock()
			}
		}()
	}
	for i := 0; i < 27; i++ {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	elapsed := time.Since(start)
	close(stop)
	wg.Wait()
	t.Logf("270 × %d KB in %v; heap in use before %d MB, peak %d MB", len(file)>>10, elapsed, before.HeapInuse>>20, peak>>20)
	if ok != 270 || bad != 0 {
		t.Fatalf("ok %d bad %d", ok, bad)
	}
	if elapsed > 30*time.Second {
		t.Errorf("took %v", elapsed)
	}
	// The test process also holds the client side (the 500 KB fixture and 8 request bodies), so the
	// bound here is on the heap; the process RSS bound (< 120 MB) is checked live in LAB-91-S2.
	if peak > 120<<20 {
		t.Errorf("peak heap %d MB", peak>>20)
	}
}

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}
