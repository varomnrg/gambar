// Package core is what the dashboard, MCP and upload sessions share: committing an upload under a
// fresh code, links, permissions for permanent deletion, and rebuilding originals.
package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/varomnrg/gambar/internal/blocks"
	"github.com/varomnrg/gambar/internal/code"
	"github.com/varomnrg/gambar/internal/config"
	"github.com/varomnrg/gambar/internal/media"
	"github.com/varomnrg/gambar/internal/queue"
	"github.com/varomnrg/gambar/internal/stats"
	"github.com/varomnrg/gambar/internal/store"
)

// Version is set by main.
var Version = "dev"

// App holds the shared parts.
type App struct {
	Cfg   config.Config
	St    *store.Store
	Queue *queue.Queue
	Stats *stats.Counter
	Log   *slog.Logger
}

// UploadOpts are an upload's settings.
type UploadOpts struct {
	Title       string
	Description string
	Tags        []string
	AlbumID     int64
	Public      bool
	ExpiresAt   time.Time
	TokenID     int64
	SessionID   int64
	Temporary   bool
}

// Upload ingests r and commits it under a new code, retrying on the rare code clash.
func (a *App) Upload(ctx context.Context, r io.Reader, o UploadOpts) (store.Image, error) {
	in, err := media.Ingest(r, a.Cfg.MaxImageBytes, a.St.TempDir())
	if err != nil {
		return store.Image{}, err
	}
	n := store.NewImage{
		Ext: in.Kind.Ext, MIME: in.Kind.MIME, Bytes: in.Bytes, Width: in.Width, Height: in.Height,
		Title: o.Title, Description: o.Description, Public: o.Public, AlbumID: o.AlbumID, ExpiresAt: o.ExpiresAt,
		TokenID: o.TokenID, SessionID: o.SessionID, Temporary: o.Temporary, Tags: o.Tags,
		CameraMake: in.Details.Make, CameraModel: in.Details.Model, Lens: in.Details.Lens, TakenAt: in.Details.TakenAt,
		GPS: in.Details.GPS, GPSLat: in.Details.Lat, GPSLon: in.Details.Lon, Orientation: in.Details.Orientation,
		XMP: in.XMP, MetaBytes: in.MetaBytes, PubFile: in.PubFile, MetaFile: in.MetaFile,
	}
	for attempt := 0; attempt < 5; attempt++ {
		n.Code = code.New(a.Cfg.CodeLetters)
		err = a.St.Insert(ctx, n)
		if !errors.Is(err, store.ErrCodeTaken) {
			break
		}
	}
	if err != nil {
		in.Cleanup()
		return store.Image{}, err
	}
	if a.Queue != nil {
		a.Queue.Kick()
	}
	return a.St.Get(ctx, n.Code)
}

// PublicURL is an image's public link.
func (a *App) PublicURL(im store.Image) string { return a.Cfg.PublicBaseURL + "/" + im.Filename() }

// PrivateURL is an image's page in the dashboard.
func (a *App) PrivateURL(im store.Image) string { return a.Cfg.PrivateBaseURL + "/images/" + im.Code }

// ThumbURL is the thumbnail on the private site.
func (a *App) ThumbURL(im store.Image) string {
	return a.Cfg.PrivateBaseURL + "/thumb/" + im.Code + ".jpg"
}

// UploadURL is an upload session's address (public site when there is one).
func (a *App) UploadURL(secret string) string { return a.Cfg.PublicBaseURL + "/u/" + secret }

// DeleteAsAgent permanently deletes images the agent token may delete (its own temporary session
// uploads, D30) and reports the codes it refused.
func (a *App) DeleteAsAgent(ctx context.Context, tokenID int64, codes []string) (deleted int, refused []string, err error) {
	var ok []string
	for _, c := range codes {
		allowed, err := a.St.DeletableBy(ctx, c, tokenID)
		if err != nil {
			return 0, nil, err
		}
		if allowed {
			ok = append(ok, c)
		} else {
			refused = append(refused, c)
		}
	}
	deleted, err = a.St.Delete(ctx, ok)
	return deleted, refused, err
}

// WriteOriginal writes the original upload, rebuilt from the public file and its saved metadata.
func (a *App) WriteOriginal(ctx context.Context, im store.Image, w io.Writer) error {
	pub, err := os.Open(a.St.ImagePath(im.Code, im.Ext))
	if err != nil {
		return err
	}
	defer pub.Close()
	if im.MetaBytes == 0 {
		_, err := io.Copy(w, pub)
		return err
	}
	meta, err := os.Open(a.St.MetaPath(im.Code))
	if err != nil {
		return err
	}
	defer meta.Close()
	k, ok := media.KindByExt(im.Ext)
	if !ok {
		return fmt.Errorf("unknown type %q", im.Ext)
	}
	return blocks.Rebuild(k.Format, pub, meta, w)
}

// ParseExpiry turns "never", "1d", "7d", "30d", a number of days, or a YYYY-MM-DD date into a time
// (zero = never). A date means the end of that day UTC.
func ParseExpiry(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	switch s {
	case "", "never", "0":
		return time.Time{}, nil
	}
	var days int
	if _, err := fmt.Sscanf(strings.TrimSuffix(s, "d"), "%d", &days); err == nil && !strings.Contains(s, "-") {
		if days < 1 || days > 3650 {
			return time.Time{}, fmt.Errorf("%w: expiry days must be 1 to 3650", store.ErrInvalid)
		}
		return now.Add(time.Duration(days) * 24 * time.Hour), nil
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		if t2, err2 := time.Parse(time.RFC3339, strings.ToUpper(s)); err2 == nil {
			return t2, nil
		}
		return time.Time{}, fmt.Errorf("%w: expiry must be never, a number of days, or YYYY-MM-DD", store.ErrInvalid)
	}
	return t.Add(24*time.Hour - time.Second), nil
}

// HumanBytes formats a size.
func HumanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
