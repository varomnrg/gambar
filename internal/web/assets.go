package web

import (
	"embed"
	"io"
	"io/fs"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/varomnrg/rupa"
)

// RupaVersion is the pinned design library version, read from go.mod through the build info so a
// dependency update changes it with no code edit. It is part of the asset path, so rupa's one-year
// cache stays correct across upgrades.
var RupaVersion = rupaVersion()

// RupaPath is where rupa's files are served.
var RupaPath = "/rupa/" + RupaVersion + "/"

func rupaVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, d := range bi.Deps {
			if d.Path == "github.com/varomnrg/rupa" {
				if d.Replace != nil {
					return "dev"
				}
				return d.Version
			}
		}
	}
	return "dev"
}

//go:embed static
var static embed.FS

// MarkSVG is gambar's pictogram (rupa logo system: solid picture with its sun, no tile), drawn in
// currentColor with cut-outs in --rupa-mark-cut.
const MarkSVG = `<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4.5" width="18" height="15" rx="2.5" fill="currentColor" stroke="currentColor" stroke-width="1" stroke-linejoin="round"/><path d="M5 18l4.2-4.5 3.4 3.4 2.4-2.4 4 3.5z" style="fill:var(--rupa-mark-cut)"/><circle cx="15.6" cy="9.2" r="2.2" style="fill:var(--rupa-mark-cut)"/></svg>`

// faviconSVG is the same pictogram filled with gambar's light-theme colour.
const faviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="3" y="4.5" width="18" height="15" rx="2.5" fill="#d7261e" stroke="#d7261e" stroke-width="1" stroke-linejoin="round"/><path d="M5 18l4.2-4.5 3.4 3.4 2.4-2.4 4 3.5z" fill="#faf8f3"/><circle cx="15.6" cy="9.2" r="2.2" fill="#faf8f3"/></svg>`

func favicon(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	io.WriteString(w, faviconSVG)
}

var rupaHandler = http.StripPrefix(strings.TrimSuffix(RupaPath, "/"), rupa.Handler())

func (s *Server) rupa(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, RupaPath) {
		http.NotFound(w, r)
		return
	}
	rupaHandler.ServeHTTP(w, r)
}

var staticFS, _ = fs.Sub(static, "static")

func staticHandler() http.Handler {
	files := http.FileServer(http.FS(staticFS))
	return http.StripPrefix("/static", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		files.ServeHTTP(w, r)
	}))
}
