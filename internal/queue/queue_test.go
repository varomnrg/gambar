package queue

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/varomnrg/gambar/internal/ocr"
	"github.com/varomnrg/gambar/internal/store"
)

func fakeTesseract(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tesseract")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func addPNG(t *testing.T, st *store.Store, code string, w, h int) {
	t.Helper()
	var b bytes.Buffer
	png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h)))
	f, _ := os.CreateTemp(st.TempDir(), "pub-*")
	f.Write(b.Bytes())
	f.Close()
	if err := st.Insert(context.Background(), store.NewImage{Code: code, Ext: "png", MIME: "image/png", Bytes: int64(b.Len()), Width: w, Height: h, PubFile: f.Name()}); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, st *store.Store, code string, ok func(store.Image) bool) store.Image {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		im, err := st.Get(context.Background(), code)
		if err == nil && ok(im) {
			return im
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: timed out, last %+v", code, im)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func run(t *testing.T, st *store.Store, r ocr.Reader) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	q := New(st, r, slog.New(slog.NewTextHandler(io.Discard, nil)))
	done := make(chan struct{})
	go func() { q.Run(ctx); close(done) }()
	return func() { cancel(); <-done }
}

func TestThumbAndOCR(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	addPNG(t, st, "Aaaaaaa0001", 1000, 500)
	stop := run(t, st, ocr.Reader{Program: fakeTesseract(t, `echo "connection   refused"`)})
	defer stop()
	im := waitFor(t, st, "Aaaaaaa0001", func(im store.Image) bool { return im.ThumbState == "done" && im.OCRState == "done" })
	if im.OCRText != "connection refused" {
		t.Errorf("ocr text %q", im.OCRText)
	}
	f, err := os.Open(st.ThumbPath(im.Code))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, err := jpeg.DecodeConfig(f)
	if err != nil || cfg.Width != ThumbWidth || cfg.Height != 200 {
		t.Errorf("thumb %dx%d %v", cfg.Width, cfg.Height, err)
	}
	l, _, _ := st.List(context.Background(), store.Filter{Query: "refused"})
	if len(l) != 1 {
		t.Error("OCR text not searchable")
	}
}

// Pending work survives a restart, and a hanging OCR run is cut off and marked failed.
func TestRestartAndTimeout(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	addPNG(t, st, "Bbbbbbb0002", 40, 40)
	st.Close() // "restart" before any worker ran

	st, err = store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stop := run(t, st, ocr.Reader{Program: fakeTesseract(t, "sleep 30"), Timeout: 300 * time.Millisecond})
	defer stop()
	start := time.Now()
	im := waitFor(t, st, "Bbbbbbb0002", func(im store.Image) bool { return im.ThumbState == "done" && im.OCRState != "pending" })
	if im.OCRState != "failed" {
		t.Errorf("ocr state %q, want failed", im.OCRState)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("timeout took %v", d)
	}
}

func TestOCRDisabledSkips(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	addPNG(t, st, "Ccccccc0003", 10, 10)
	stop := run(t, st, ocr.Reader{})
	defer stop()
	waitFor(t, st, "Ccccccc0003", func(im store.Image) bool { return im.OCRState == "skipped" && im.ThumbState == "done" })
}
