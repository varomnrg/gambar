// Package queue makes thumbnails and reads text (OCR) after upload. Pending work is a column on the
// image row, so the queue survives restarts: it looks for pending rows at start-up and whenever a
// new image arrives. This is gambar's only background work.
package queue

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/varomnrg/gambar/internal/media"
	"github.com/varomnrg/gambar/internal/ocr"
	"github.com/varomnrg/gambar/internal/store"
)

// ThumbWidth is the thumbnail width in pixels.
const ThumbWidth = 400

// Queue runs the two workers.
type Queue struct {
	st     *store.Store
	ocr    ocr.Reader
	log    *slog.Logger
	thumbs chan struct{}
	texts  chan struct{}
	wg     sync.WaitGroup
}

// New returns a queue; call Run to start it.
func New(st *store.Store, r ocr.Reader, log *slog.Logger) *Queue {
	return &Queue{st: st, ocr: r, log: log, thumbs: make(chan struct{}, 1), texts: make(chan struct{}, 1)}
}

// Kick tells the workers there may be new work.
func (q *Queue) Kick() {
	select {
	case q.thumbs <- struct{}{}:
	default:
	}
	select {
	case q.texts <- struct{}{}:
	default:
	}
}

// Run works until ctx ends.
func (q *Queue) Run(ctx context.Context) {
	q.wg.Add(2)
	go q.loop(ctx, q.thumbs, "thumb_state", q.thumb)
	go q.loop(ctx, q.texts, "ocr_state", q.text)
	q.Kick()
	q.wg.Wait()
}

func (q *Queue) loop(ctx context.Context, wake chan struct{}, column string, do func(context.Context, store.Image) string) {
	defer q.wg.Done()
	for {
		for {
			items, err := q.st.Pending(ctx, column, 20)
			if err != nil || len(items) == 0 {
				break
			}
			for _, im := range items {
				if ctx.Err() != nil {
					return
				}
				state := do(ctx, im)
				var err error
				if column == "thumb_state" {
					err = q.st.SetThumb(ctx, im.Code, state)
				} else if state != "done" {
					err = q.st.SetOCR(ctx, im.Code, "", state)
				}
				if err != nil && ctx.Err() == nil {
					q.log.Error("queue: record result", "work", column, "code", im.Code, "err", err)
					time.Sleep(time.Second)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
	}
}

func (q *Queue) thumb(ctx context.Context, im store.Image) string {
	if im.Ext == "avif" {
		return "skipped"
	}
	m, err := media.Scaled(q.st.ImagePath(im.Code, im.Ext), im.Orientation, ThumbWidth, true)
	if err != nil {
		q.log.Warn("queue: thumbnail failed", "code", im.Code)
		return "failed"
	}
	dst := q.st.ThumbPath(im.Code)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "failed"
	}
	tmp, err := os.CreateTemp(q.st.TempDir(), "thumb-*")
	if err != nil {
		return "failed"
	}
	if err := media.WriteJPEG(tmp, m, 80); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return "failed"
	}
	tmp.Close()
	if err := os.Rename(tmp.Name(), dst); err != nil {
		os.Remove(tmp.Name())
		return "failed"
	}
	return "done"
}

func (q *Queue) text(ctx context.Context, im store.Image) string {
	switch im.Ext {
	case "png", "jpg", "webp":
	default:
		return "skipped"
	}
	if q.ocr.Program == "" {
		return "skipped"
	}
	txt, err := q.ocr.Read(ctx, q.st.ImagePath(im.Code, im.Ext))
	if err != nil {
		if ctx.Err() != nil { // shutting down: leave it pending for the next start
			return "pending"
		}
		q.log.Warn("queue: ocr failed", "code", im.Code)
		return "failed"
	}
	if err := q.st.SetOCR(ctx, im.Code, txt, "done"); err != nil {
		return "pending"
	}
	return "done"
}
