// Package web serves gambar's two sites: the private dashboard (network-trusted) and the public
// site, which serves only public image files, MCP (token) and upload sessions.
package web

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/varomnrg/gambar/internal/code"
	"github.com/varomnrg/gambar/internal/config"
	"github.com/varomnrg/gambar/internal/core"
	"github.com/varomnrg/gambar/internal/mcpserver"
	"github.com/varomnrg/gambar/internal/media"
	"github.com/varomnrg/gambar/internal/store"
)

// Limiter slows a client after too many failures in a minute.
type Limiter struct {
	max  int
	mu   sync.Mutex
	hits map[string][]time.Time
	now  func() time.Time
}

// NewLimiter allows max failures per minute per key.
func NewLimiter(max int) *Limiter {
	return &Limiter{max: max, hits: map[string][]time.Time{}, now: time.Now}
}

// Blocked reports whether key is over its failure budget.
func (l *Limiter) Blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recent(key)) >= l.max
}

// Fail records a failure for key.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hits[key] = append(l.recent(key), l.now())
	if len(l.hits) > 10000 { // bound memory: drop the oldest picture of the world
		l.hits = map[string][]time.Time{}
	}
}

func (l *Limiter) recent(key string) []time.Time {
	cut := l.now().Add(-time.Minute)
	h := l.hits[key]
	i := 0
	for i < len(h) && h[i].Before(cut) {
		i++
	}
	h = h[i:]
	if len(h) == 0 {
		delete(l.hits, key)
		return nil
	}
	l.hits[key] = h
	return h
}

// ClientIP is the client address: the configured header on the public site, else the TCP peer.
func ClientIP(r *http.Request, header string) string {
	if header != "" {
		if v := strings.TrimSpace(strings.Split(r.Header.Get(header), ",")[0]); v != "" {
			return v
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// Server holds both sites.
type Server struct {
	App      *core.App
	misses   *Limiter // unknown public paths
	authFail *Limiter // bad tokens and sessions
	csrf     *http.CrossOriginProtection
}

// New returns the server.
func New(app *core.App) *Server {
	csrf := http.NewCrossOriginProtection()
	csrf.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
	}))
	return &Server{App: app, misses: NewLimiter(30), authFail: NewLimiter(10), csrf: csrf}
}

func (s *Server) ip(r *http.Request) string { return ClientIP(r, s.App.Cfg.ClientIPHeader) }

func (s *Server) mcp() http.Handler {
	h := mcpserver.Handler(s.App, func(r *http.Request) bool { return !s.authFail.Blocked(s.ip(r)) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w}
		h.ServeHTTP(rec, r)
		if rec.status == http.StatusUnauthorized {
			s.authFail.Fail(s.ip(r))
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Public is the public site. It has no dashboard routes at all.
func (s *Server) Public() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET "+AgentGuidePath, s.agentGuideHandler(func(c config.Config) string { return c.PublicBaseURL }))
	m := s.mcp()
	for _, method := range []string{"GET", "POST", "DELETE", "OPTIONS"} {
		mux.Handle(method+" /mcp", m)
	}
	mux.HandleFunc("POST /u/{secret}", s.upload)
	mux.HandleFunc("GET /{$}", s.publicHome)
	mux.HandleFunc("GET /rupa/", s.rupa)
	mux.Handle("GET /static/app.css", staticHandler())
	mux.HandleFunc("GET /favicon.svg", favicon)
	mux.HandleFunc("GET /{file}", s.publicFile)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { s.notFound(w, r) })
	return securityHeaders(mux)
}

func health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	io.WriteString(w, "ok\n")
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	ip := s.ip(r)
	if s.misses.Blocked(ip) {
		http.Error(w, "slow_down", http.StatusTooManyRequests)
		return
	}
	s.misses.Fail(ip)
	http.NotFound(w, r)
}

// publicFile serves /<code>.<ext> when the image is public, not trashed and not expired.
func (s *Server) publicFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	c, ext, ok := strings.Cut(name, ".")
	if !ok || !code.Pattern.MatchString(c) || s.misses.Blocked(s.ip(r)) {
		s.notFound(w, r)
		return
	}
	im, err := s.App.St.Get(r.Context(), c)
	if err != nil || im.Ext != ext || !im.Served(s.App.St.Now()) {
		s.notFound(w, r)
		return
	}
	f, err := os.Open(s.App.St.ImagePath(im.Code, im.Ext))
	if err != nil {
		s.notFound(w, r)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", im.MIME)
	h.Set("Cache-Control", "public, max-age=300")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	h.Set("Content-Disposition", `inline; filename="`+im.Filename()+`"`)
	if r.Method == http.MethodGet && s.App.Stats != nil {
		s.App.Stats.Record(im.Code, s.ip(r), r.UserAgent(), r.Referer())
	}
	http.ServeContent(w, r, im.Filename(), im.CreatedAt, f)
}

// UploadResult is one file's outcome in an upload-session response.
type UploadResult struct {
	Name  string `json:"name"`
	Code  string `json:"code,omitempty"`
	URL   string `json:"url,omitempty"`
	Bytes int64  `json:"bytes,omitempty"`
	Error string `json:"error,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// upload takes multipart "file" parts into a session, streaming each part straight through the
// metadata filter to disk. Several requests may run in parallel.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	ip := s.ip(r)
	if s.authFail.Blocked(ip) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "slow_down"})
		return
	}
	se, err := s.App.St.OpenSession(r.Context(), r.PathValue("secret"))
	if err != nil {
		s.authFail.Fail(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_session"})
		return
	}
	ct, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || ct != "multipart/form-data" || params["boundary"] == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request", "detail": "send multipart/form-data with file parts"})
		return
	}
	// Bound the whole request: every remaining slot at the size limit, plus headers.
	left := int64(se.MaxFiles-se.UsedFiles) + 1
	r.Body = http.MaxBytesReader(w, r.Body, left*(s.App.Cfg.MaxImageBytes+64<<10))
	mr := multipart.NewReader(r.Body, params["boundary"])
	d := se.Defaults
	opts := core.UploadOpts{Description: d.Description, Tags: d.Tags, AlbumID: d.AlbumID, Public: d.Public,
		TokenID: se.TokenID, SessionID: se.ID, Temporary: se.Temporary}
	if d.ExpiresAt > 0 {
		opts.ExpiresAt = time.Unix(d.ExpiresAt, 0)
	}
	var out []UploadResult
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			out = append(out, UploadResult{Error: "bad_request"})
			break
		}
		if part.FormName() != "file" {
			part.Close()
			continue
		}
		res := UploadResult{Name: part.FileName()}
		if err := s.App.St.TakeSlot(r.Context(), se.ID); err != nil {
			res.Error = "session_full"
			io.Copy(io.Discard, io.LimitReader(part, s.App.Cfg.MaxImageBytes+1))
			part.Close()
			out = append(out, res)
			continue
		}
		o := opts
		o.Title = d.Title
		if o.Title == "" {
			o.Title = mcpserver.BaseName(part.FileName())
		}
		im, err := s.App.Upload(r.Context(), part, o)
		part.Close()
		if err != nil {
			s.App.St.ReleaseSlot(r.Context(), se.ID)
			res.Error = errCode(err)
			s.App.Log.Info("upload refused", "session", se.ID, "reason", err)
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				res.Error = "too_large"
				out = append(out, res)
				break
			}
		} else {
			res.Code, res.URL, res.Bytes = im.Code, s.App.PublicURL(im), im.Bytes
		}
		out = append(out, res)
	}
	if out == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "bad_request", "detail": "no file parts"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"images": out})
}

func errCode(err error) string {
	for _, e := range []error{media.ErrUnsupported, media.ErrTooLarge, media.ErrEmpty} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	if errors.Is(err, store.ErrInvalid) {
		return "invalid"
	}
	return "server_error"
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		// same-origin, not no-referrer: under no-referrer browsers send "Origin: null" on the
		// dashboard's own form posts, which the cross-site check then refuses.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}
