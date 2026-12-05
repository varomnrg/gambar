package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/varomnrg/gambar/internal/config"
	"github.com/varomnrg/gambar/internal/core"
	"github.com/varomnrg/gambar/internal/media"
	"github.com/varomnrg/gambar/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

var funcs = template.FuncMap{
	"bytes": core.HumanBytes,
	"date":  func(t time.Time) string { return t.Local().Format("2 Jan 2006") },
	"datetime": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Local().Format("2 Jan 2006 15:04")
	},
	"ago":   ago,
	"mark":  func() template.HTML { return template.HTML(MarkSVG) },
	"rupa":  func() string { return RupaPath },
	"join":  strings.Join,
	"words": func(s string) string { return strings.ReplaceAll(s, "_", " ") },
	"query": func(v url.Values) template.URL { return template.URL(v.Encode()) },
	"isodate": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Local().Format("2006-01-02")
	},
	"inc":    func(i int) int { return i + 1 },
	"status": status,
	"fields": func() []string {
		var out []string
		for f := range store.RuleFields {
			out = append(out, f)
		}
		sort.Strings(out)
		return out
	},
	"ops": func(f string) []string { return store.RuleFields[f] },
}

var pages = template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html"))

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "yesterday"
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
	return t.Local().Format("2 Jan 2006")
}

// Private is the dashboard site: network-trusted, plus MCP and upload sessions.
func (s *Server) Private() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", health)
	mux.HandleFunc("GET "+AgentGuidePath, s.agentGuideHandler(func(c config.Config) string { return c.PrivateBaseURL }))
	m := s.mcp()
	for _, method := range []string{"GET", "POST", "DELETE", "OPTIONS"} {
		mux.Handle(method+" /mcp", m)
	}
	mux.HandleFunc("POST /u/{secret}", s.upload)
	mux.HandleFunc("GET /rupa/", s.rupa)
	mux.Handle("GET /static/", staticHandler())
	mux.HandleFunc("GET /favicon.svg", favicon)

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/images", http.StatusSeeOther) })
	mux.HandleFunc("GET /images", s.imagesPage)
	mux.HandleFunc("GET /images/{code}", s.imagePage)
	mux.HandleFunc("GET /albums", s.albumsPage)
	mux.HandleFunc("GET /albums/smart/new", s.smartEditPage)
	mux.HandleFunc("GET /albums/smart/{id}/edit", s.smartEditPage)
	mux.HandleFunc("GET /trash", s.trashPage)
	mux.HandleFunc("GET /connect", s.connectPage)
	mux.HandleFunc("GET /settings", s.settingsPage)

	mux.HandleFunc("GET /thumb/{file}", s.thumb)
	mux.HandleFunc("GET /file/{file}", s.privateFile)
	mux.HandleFunc("GET /original/{code}", s.original)

	post := func(p string, h http.HandlerFunc) { mux.HandleFunc("POST "+p, s.sameOrigin(h)) }
	post("/upload", s.dashUpload)
	post("/images/{code}", s.updateImage)
	post("/bulk", s.bulk)
	post("/albums", s.createAlbum)
	post("/albums/{id}/rename", s.renameAlbum)
	post("/albums/{id}/delete", s.deleteAlbum)
	post("/albums/smart", s.saveSmart)
	post("/albums/smart/{id}/delete", s.deleteSmart)
	post("/tokens", s.createToken)
	post("/tokens/{id}/revoke", s.revokeToken)
	post("/trash/empty", s.emptyTrash)
	mux.HandleFunc("/", http.NotFound)
	return securityHeaders(mux)
}

// sameOrigin refuses state changes from other sites (the dashboard has no login, as folio's). It
// uses Go's CrossOriginProtection: browsers mark every request with Sec-Fetch-Site, and older ones
// with Origin; a same-origin form post passes even when the browser sends "Origin: null".
func (s *Server) sameOrigin(next http.HandlerFunc) http.HandlerFunc {
	h := s.csrf.Handler(next)
	return h.ServeHTTP
}

type page struct {
	Title   string
	Nav     string
	Version string
	Counts  struct{ Images, Trash int }
	Flash   string
	Error   string
	Data    any
	Wide    bool // media grids use rupa's wide page
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name, nav, title string, data any) {
	p := page{Title: title, Nav: nav, Version: core.Version, Data: data, Flash: r.URL.Query().Get("ok"), Error: r.URL.Query().Get("err"),
		Wide: name == "images.html" || name == "albums.html" || name == "image.html"}
	if u, err := s.App.St.DiskUsage(r.Context()); err == nil {
		p.Counts.Images, p.Counts.Trash = u.Count-u.Trashed, u.Trashed
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; frame-ancestors 'none'")
	if err := pages.ExecuteTemplate(w, name, p); err != nil {
		s.App.Log.Error("render", "page", name, "err", err)
	}
}

func back(w http.ResponseWriter, r *http.Request, to, key, msg string) {
	if to == "" {
		to = r.Header.Get("Referer")
	}
	if to == "" {
		to = "/images"
	}
	u, err := url.Parse(to)
	if err != nil || u.Host != "" && u.Host != r.Host {
		u, _ = url.Parse("/images")
	}
	q := u.Query()
	q.Del("ok")
	q.Del("err")
	if msg != "" {
		q.Set(key, msg)
	}
	u.RawQuery = q.Encode()
	u.Scheme, u.Host = "", ""
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// --- Images list ---

type listData struct {
	Images     []store.Image
	Total      int
	Views      map[string]int
	Query      url.Values
	Filter     store.Filter
	View       string
	Albums     []store.Album
	Smart      []store.SmartAlbum
	Tags       []string
	Uploaders  []string
	Heading    string
	Sub        string
	AlbumID    int64
	SmartID    int64
	Next, Prev string
	Now        time.Time
	PublicBase string
}

const pageSize = 60

func (s *Server) listFor(r *http.Request, f store.Filter) (listData, error) {
	ctx := r.Context()
	q := r.URL.Query()
	f.Query = q.Get("q")
	f.Tag = q.Get("tag")
	f.Visibility = q.Get("show")
	f.Starred = q.Get("starred") == "1" || f.Starred
	f.Uploader = q.Get("uploader")
	f.Type = q.Get("type")
	f.Limit = pageSize
	off, _ := strconv.Atoi(q.Get("offset"))
	f.Offset = max(off, 0)
	if id, err := strconv.ParseInt(q.Get("album"), 10, 64); err == nil && id > 0 {
		f.AlbumID = id
	}
	var d listData
	if id, err := strconv.ParseInt(q.Get("smart"), 10, 64); err == nil && id > 0 {
		sa, err := s.App.St.SmartAlbum(ctx, id, "")
		if err != nil {
			return d, err
		}
		f.SmartAlbum = &sa.Rule
		d.SmartID, d.Heading = id, sa.Name
		d.Sub = "Smart album"
	}
	list, total, err := s.App.St.List(ctx, f)
	if err != nil {
		return d, err
	}
	d.Images, d.Total, d.Filter, d.Query, d.Now = list, total, f, q, s.App.St.Now()
	d.PublicBase = s.App.Cfg.PublicBaseURL
	d.View = q.Get("view")
	if d.View != "list" {
		d.View = "grid"
	}
	d.Views, _ = s.App.Stats.Totals(ctx)
	d.Albums, _ = s.App.St.Albums(ctx)
	d.Smart, _ = s.App.St.SmartAlbums(ctx)
	if tags, err := s.App.St.Tags(ctx); err == nil {
		for t := range tags {
			d.Tags = append(d.Tags, t)
		}
		sort.Strings(d.Tags)
	}
	if toks, err := s.App.St.Tokens(ctx); err == nil {
		for _, t := range toks {
			d.Uploaders = append(d.Uploaders, t.Name)
		}
	}
	if f.AlbumID > 0 {
		if a, err := s.App.St.AlbumByID(ctx, f.AlbumID); err == nil {
			d.AlbumID, d.Heading, d.Sub = a.ID, a.Name, "Album"
		}
	}
	if f.Offset+len(list) < total {
		nq := cloneQ(q)
		nq.Set("offset", strconv.Itoa(f.Offset+pageSize))
		d.Next = "?" + nq.Encode()
	}
	if f.Offset > 0 {
		pq := cloneQ(q)
		pq.Set("offset", strconv.Itoa(max(f.Offset-pageSize, 0)))
		d.Prev = "?" + pq.Encode()
	}
	return d, nil
}

func cloneQ(q url.Values) url.Values {
	out := url.Values{}
	for k, v := range q {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func (s *Server) imagesPage(w http.ResponseWriter, r *http.Request) {
	d, err := s.listFor(r, store.Filter{})
	if err != nil {
		http.Error(w, "bad filter", http.StatusBadRequest)
		return
	}
	nav := "images"
	if d.Filter.Starred {
		nav = "starred"
	}
	if d.AlbumID > 0 || d.SmartID > 0 {
		nav = "albums"
	}
	if d.Heading == "" {
		d.Heading = "Images"
		if nav == "starred" {
			d.Heading = "Starred"
		}
	}
	s.render(w, r, "images.html", nav, d.Heading, d)
}

func (s *Server) trashPage(w http.ResponseWriter, r *http.Request) {
	d, err := s.listFor(r, store.Filter{Trashed: true})
	if err != nil {
		http.Error(w, "bad filter", http.StatusBadRequest)
		return
	}
	d.Heading = "Trash"
	d.View = "list"
	s.render(w, r, "trash.html", "trash", "Trash", d)
}

// --- One image ---

type imageData struct {
	Image    store.Image
	URL      string
	Status   string
	Views    any
	Albums   []store.Album
	Now      time.Time
	HasThumb bool
}

func status(im store.Image, now time.Time) string {
	switch {
	case im.Trashed():
		return "trashed"
	case im.Expired(now):
		return "expired"
	case !im.Public:
		return "private"
	}
	return "public"
}

func (s *Server) imagePage(w http.ResponseWriter, r *http.Request) {
	im, err := s.App.St.Get(r.Context(), r.PathValue("code"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d := imageData{Image: im, URL: s.App.PublicURL(im), Now: s.App.St.Now(), HasThumb: im.ThumbState == "done"}
	d.Status = status(im, d.Now)
	if sum, err := s.App.Stats.For(r.Context(), im.Code); err == nil {
		d.Views = sum
	}
	d.Albums, _ = s.App.St.Albums(r.Context())
	title := im.Title
	if title == "" {
		title = im.Code
	}
	s.render(w, r, "image.html", "images", title, d)
}

func (s *Server) updateImage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c := r.PathValue("code")
	im, err := s.App.St.Get(ctx, c)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		back(w, r, "", "err", "Could not read the form.")
		return
	}
	switch r.FormValue("action") {
	case "star":
		v := !im.Starred
		err = s.App.St.UpdateImage(ctx, c, store.Update{Starred: &v})
	case "trash":
		_, err = s.App.St.Trash(ctx, []string{c})
		if err == nil {
			back(w, r, "/images", "ok", "Moved to Trash.")
			return
		}
	case "restore":
		_, err = s.App.St.Restore(ctx, []string{c})
	case "delete":
		_, err = s.App.St.Delete(ctx, []string{c})
		if err == nil {
			back(w, r, "/trash", "ok", "Deleted permanently.")
			return
		}
	default: // the edit form
		u := store.Update{}
		title, desc := r.FormValue("title"), r.FormValue("description")
		u.Title, u.Description = &title, &desc
		tags := strings.FieldsFunc(r.FormValue("tags"), func(r rune) bool { return r == ',' || r == ' ' })
		u.SetTags = &tags
		alb, _ := strconv.ParseInt(r.FormValue("album"), 10, 64)
		if name := strings.TrimSpace(r.FormValue("new_album")); name != "" {
			a, err := s.App.St.EnsureAlbum(ctx, name)
			if err != nil {
				back(w, r, "", "err", "Album name is not valid.")
				return
			}
			alb = a.ID
		}
		u.AlbumID = &alb
		pub := r.FormValue("public") == "1"
		u.Public = &pub
		if e := r.FormValue("expires"); e != "keep" {
			t, err := core.ParseExpiry(e, s.App.St.Now())
			if err != nil {
				back(w, r, "", "err", "Expiry is not valid.")
				return
			}
			u.ExpiresAt = &t
		} else if pub && im.Expired(s.App.St.Now()) {
			back(w, r, "", "err", "This image has expired. Choose a new expiry to make it public again.")
			return
		}
		err = s.App.St.UpdateImage(ctx, c, u)
	}
	if err != nil {
		back(w, r, "", "err", "That did not work: "+friendly(err))
		return
	}
	back(w, r, "", "ok", "Saved.")
}

func friendly(err error) string {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "not found."
	case errors.Is(err, store.ErrConflict):
		return "that name is taken."
	case errors.Is(err, store.ErrInvalid):
		return strings.TrimPrefix(err.Error(), "invalid: ")
	case errors.Is(err, media.ErrUnsupported):
		return "not a PNG, JPEG, WebP, GIF or AVIF image."
	case errors.Is(err, media.ErrTooLarge):
		return "the file is over the size limit."
	}
	return "please try again."
}

// bulk applies one action to the selected codes (or to a whole selection kind on the Trash page).
func (s *Server) bulk(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		back(w, r, "", "err", "Could not read the form.")
		return
	}
	codes := r.Form["code"]
	action := r.FormValue("action")
	if len(codes) == 0 && action != "delete_expired" && action != "delete_album" {
		back(w, r, "", "err", "Select at least one image.")
		return
	}
	var n int
	var err error
	t, f := true, false
	switch action {
	case "public", "private":
		for _, c := range codes {
			v := action == "public"
			u := store.Update{Public: &v}
			if v {
				if im, e := s.App.St.Get(ctx, c); e == nil && im.Expired(s.App.St.Now()) {
					zero := time.Time{}
					u.ExpiresAt = &zero // making expired images public in bulk clears their expiry
				}
			}
			if err = s.App.St.UpdateImage(ctx, c, u); err == nil {
				n++
			}
		}
	case "star", "unstar":
		v := &t
		if action == "unstar" {
			v = &f
		}
		for _, c := range codes {
			if err = s.App.St.UpdateImage(ctx, c, store.Update{Starred: v}); err == nil {
				n++
			}
		}
	case "expire":
		var at time.Time
		at, err = core.ParseExpiry(r.FormValue("expires"), s.App.St.Now())
		if err == nil {
			for _, c := range codes {
				if err = s.App.St.UpdateImage(ctx, c, store.Update{ExpiresAt: &at}); err == nil {
					n++
				}
			}
		}
	case "album":
		alb, _ := strconv.ParseInt(r.FormValue("album"), 10, 64)
		for _, c := range codes {
			if err = s.App.St.UpdateImage(ctx, c, store.Update{AlbumID: &alb}); err == nil {
				n++
			}
		}
	case "tag", "untag":
		tag := r.FormValue("tag")
		for _, c := range codes {
			u := store.Update{AddTags: []string{tag}}
			if action == "untag" {
				u = store.Update{RemoveTags: []string{tag}}
			}
			if err = s.App.St.UpdateImage(ctx, c, u); err == nil {
				n++
			}
		}
	case "trash":
		n, err = s.App.St.Trash(ctx, codes)
	case "restore":
		n, err = s.App.St.Restore(ctx, codes)
	case "delete":
		n, err = s.App.St.Delete(ctx, codes)
	case "delete_expired":
		n, err = s.deleteWhere(ctx, store.Filter{Visibility: "expired"})
	case "delete_album":
		id, _ := strconv.ParseInt(r.FormValue("album"), 10, 64)
		if id <= 0 {
			back(w, r, "", "err", "Choose an album.")
			return
		}
		n, err = s.deleteWhere(ctx, store.Filter{AlbumID: id})
		if m, e := s.deleteWhere(ctx, store.Filter{AlbumID: id, Trashed: true}); e == nil {
			n += m
		}
	default:
		back(w, r, "", "err", "Unknown action.")
		return
	}
	if err != nil {
		back(w, r, "", "err", fmt.Sprintf("%d done, then: %s", n, friendly(err)))
		return
	}
	back(w, r, "", "ok", fmt.Sprintf("%d %s.", n, plural(n, "image", "images")))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func (s *Server) deleteWhere(ctx context.Context, f store.Filter) (int, error) {
	total := 0
	for {
		f.Limit = 200
		list, _, err := s.App.St.List(ctx, f)
		if err != nil || len(list) == 0 {
			return total, err
		}
		codes := make([]string, len(list))
		for i, im := range list {
			codes[i] = im.Code
		}
		n, err := s.App.St.Delete(ctx, codes)
		total += n
		if err != nil || n == 0 {
			return total, err
		}
	}
}

func (s *Server) emptyTrash(w http.ResponseWriter, r *http.Request) {
	n, err := s.deleteWhere(r.Context(), store.Filter{Trashed: true})
	if err != nil {
		back(w, r, "/trash", "err", "Emptying the Trash stopped: "+friendly(err))
		return
	}
	back(w, r, "/trash", "ok", fmt.Sprintf("Deleted %d %s permanently.", n, plural(n, "image", "images")))
}

// dashUpload takes drag-and-drop or paste uploads (one or more "file" parts) and answers JSON.
func (s *Server) dashUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 50*(s.App.Cfg.MaxImageBytes+64<<10))
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad_request"})
		return
	}
	var out []UploadResult
	album := int64(0)
	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		if part.FormName() == "album" {
			b, _ := io.ReadAll(io.LimitReader(part, 32))
			album, _ = strconv.ParseInt(string(b), 10, 64)
			continue
		}
		if part.FormName() != "file" {
			continue
		}
		res := UploadResult{Name: part.FileName()}
		im, err := s.App.Upload(r.Context(), part, core.UploadOpts{Title: baseTitle(part.FileName()), Public: true, AlbumID: album})
		part.Close()
		if err != nil {
			res.Error = errCode(err)
		} else {
			res.Code, res.URL, res.Bytes = im.Code, s.App.PublicURL(im), im.Bytes
		}
		out = append(out, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"images": out})
}

func baseTitle(n string) string {
	if n == "" || n == "image.png" || n == "blob" {
		return ""
	}
	if i := strings.LastIndexAny(n, `/\`); i >= 0 {
		n = n[i+1:]
	}
	if i := strings.LastIndex(n, "."); i > 0 {
		n = n[:i]
	}
	return n
}

// --- files on the private site ---

func (s *Server) thumb(w http.ResponseWriter, r *http.Request) {
	c := strings.TrimSuffix(r.PathValue("file"), ".jpg")
	im, err := s.App.St.Get(r.Context(), c)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if im.ThumbState != "done" {
		// No thumbnail (AVIF or still pending): send the image itself.
		http.Redirect(w, r, "/file/"+im.Filename(), http.StatusFound)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, s.App.St.ThumbPath(c))
}

// privateFile serves any image, whatever its state, to the dashboard.
func (s *Server) privateFile(w http.ResponseWriter, r *http.Request) {
	c, ext, _ := strings.Cut(r.PathValue("file"), ".")
	im, err := s.App.St.Get(r.Context(), c)
	if err != nil || im.Ext != ext {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(s.App.St.ImagePath(im.Code, im.Ext))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", im.MIME)
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="`+im.Filename()+`"`)
	}
	http.ServeContent(w, r, im.Filename(), im.CreatedAt, f)
}

// original sends the upload exactly as received, rebuilt with its private details.
func (s *Server) original(w http.ResponseWriter, r *http.Request) {
	im, err := s.App.St.Get(r.Context(), r.PathValue("code"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", im.MIME)
	w.Header().Set("Content-Disposition", `attachment; filename="`+im.Code+"-original."+im.Ext+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if err := s.App.WriteOriginal(r.Context(), im, w); err != nil {
		s.App.Log.Error("original rebuild", "code", im.Code, "err", err)
	}
}

// --- Albums ---

type albumsData struct {
	Albums []store.Album
	Smart  []store.SmartAlbum
}

func (s *Server) albumsPage(w http.ResponseWriter, r *http.Request) {
	var d albumsData
	d.Albums, _ = s.App.St.Albums(r.Context())
	d.Smart, _ = s.App.St.SmartAlbums(r.Context())
	s.render(w, r, "albums.html", "albums", "Albums", d)
}

func (s *Server) createAlbum(w http.ResponseWriter, r *http.Request) {
	a, err := s.App.St.CreateAlbum(r.Context(), r.FormValue("name"))
	if err != nil {
		back(w, r, "/albums", "err", "Could not create it: "+friendly(err))
		return
	}
	back(w, r, "/images?album="+strconv.FormatInt(a.ID, 10), "ok", "Album created.")
}

func pathID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

func (s *Server) renameAlbum(w http.ResponseWriter, r *http.Request) {
	if err := s.App.St.RenameAlbum(r.Context(), pathID(r), r.FormValue("name")); err != nil {
		back(w, r, "", "err", "Could not rename it: "+friendly(err))
		return
	}
	back(w, r, "", "ok", "Renamed.")
}

func (s *Server) deleteAlbum(w http.ResponseWriter, r *http.Request) {
	if err := s.App.St.DeleteAlbum(r.Context(), pathID(r)); err != nil {
		back(w, r, "/albums", "err", friendly(err))
		return
	}
	back(w, r, "/albums", "ok", "Album deleted. Its images were kept.")
}

type smartEdit struct {
	ID    int64
	Name  string
	Conds []store.Cond
}

func (s *Server) smartEditPage(w http.ResponseWriter, r *http.Request) {
	d := smartEdit{Conds: []store.Cond{{Field: "tag", Op: "is"}}}
	if id := pathID(r); id > 0 {
		a, err := s.App.St.SmartAlbum(r.Context(), id, "")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		d = smartEdit{ID: a.ID, Name: a.Name, Conds: a.Rule.All}
	}
	for len(d.Conds) < 6 {
		d.Conds = append(d.Conds, store.Cond{})
	}
	s.render(w, r, "smart.html", "albums", "Smart album", d)
}

func (s *Server) saveSmart(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		back(w, r, "", "err", "Could not read the form.")
		return
	}
	var rule store.Rule
	fs, ops, vals := r.Form["field"], r.Form["op"], r.Form["value"]
	for i := range fs {
		if i >= len(ops) || i >= len(vals) || fs[i] == "" || strings.TrimSpace(vals[i]) == "" {
			continue
		}
		rule.All = append(rule.All, store.Cond{Field: fs[i], Op: ops[i], Value: strings.TrimSpace(vals[i])})
	}
	name := r.FormValue("name")
	if id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64); id > 0 {
		if old, err := s.App.St.SmartAlbum(r.Context(), id, ""); err == nil && old.Name != strings.TrimSpace(name) {
			_ = s.App.St.DeleteSmartAlbum(r.Context(), id)
		}
	}
	a, err := s.App.St.SaveSmartAlbum(r.Context(), name, rule)
	if err != nil {
		back(w, r, "", "err", "Not saved: "+friendly(err))
		return
	}
	back(w, r, "/images?smart="+strconv.FormatInt(a.ID, 10), "ok", "Smart album saved.")
}

func (s *Server) deleteSmart(w http.ResponseWriter, r *http.Request) {
	if err := s.App.St.DeleteSmartAlbum(r.Context(), pathID(r)); err != nil {
		back(w, r, "/albums", "err", friendly(err))
		return
	}
	back(w, r, "/albums", "ok", "Smart album deleted.")
}

// --- Connect and Settings ---

type connectData struct {
	Tokens     []store.Token
	NewName    string
	NewToken   string
	PrivateMCP string
	PublicMCP  string
	GuideURL   string
	Prompt     string // the copy-and-paste setup prompt; carries the new token when there is one
}

func (s *Server) connectPage(w http.ResponseWriter, r *http.Request) {
	d := s.connectData("", "")
	d.Tokens, _ = s.App.St.Tokens(r.Context())
	s.render(w, r, "connect.html", "connect", "Connect", d)
}

func (s *Server) connectData(name, token string) connectData {
	c := s.App.Cfg
	return connectData{PrivateMCP: c.PrivateBaseURL + "/mcp", PublicMCP: c.PublicBaseURL + "/mcp", NewName: name, NewToken: token,
		GuideURL: c.PublicBaseURL + AgentGuidePath, Prompt: s.SetupPrompt(token)}
}

func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	t, value, err := s.App.St.CreateToken(r.Context(), r.FormValue("name"))
	if err != nil {
		back(w, r, "/connect", "err", "Could not create it: "+friendly(err))
		return
	}
	// The token is shown once, on this response, and never stored in plain text.
	d := s.connectData(t.Name, value)
	d.Tokens, _ = s.App.St.Tokens(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, "connect.html", "connect", "Connect", d)
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	if err := s.App.St.RevokeToken(r.Context(), pathID(r)); err != nil {
		back(w, r, "/connect", "err", friendly(err))
		return
	}
	back(w, r, "/connect", "ok", "Token revoked. Agents using it stop working now.")
}

type settingsData struct {
	Usage       store.Usage
	Total       int64
	CodeLetters int
	MaxBytes    int64
	OCR         bool
	Rupa        string
	PublicBase  string
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	u, _ := s.App.St.DiskUsage(r.Context())
	d := settingsData{Usage: u, Total: u.Images + u.Thumbs + u.Meta + u.Database, CodeLetters: s.App.Cfg.CodeLetters,
		MaxBytes: s.App.Cfg.MaxImageBytes, OCR: s.App.Cfg.OCR != "", Rupa: RupaVersion, PublicBase: s.App.Cfg.PublicBaseURL}
	s.render(w, r, "settings.html", "settings", "Settings", d)
}

func (s *Server) publicHome(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; frame-ancestors 'none'")
	_ = pages.ExecuteTemplate(w, "home.html", nil)
}
