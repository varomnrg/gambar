package media

import (
	"bytes"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"testing"
)

func enc(t *testing.T, f string) []byte {
	m := image.NewRGBA(image.Rect(0, 0, 3, 2))
	var b bytes.Buffer
	switch f {
	case "png":
		png.Encode(&b, m)
	case "jpg":
		jpeg.Encode(&b, m, nil)
	case "gif":
		gif.Encode(&b, m, nil)
	}
	return b.Bytes()
}

func TestDetect(t *testing.T) {
	avif := append([]byte{0, 0, 0, 20}, []byte("ftypavif\x00\x00\x00\x00mif1")...)
	heic := append([]byte{0, 0, 0, 20}, []byte("ftypheic\x00\x00\x00\x00mif1")...)
	webp := []byte("RIFF\x10\x00\x00\x00WEBPVP8L")
	for name, c := range map[string]struct {
		head []byte
		ext  string
	}{
		"png": {enc(t, "png"), "png"}, "jpg": {enc(t, "jpg"), "jpg"}, "gif": {enc(t, "gif"), "gif"},
		"webp": {webp, "webp"}, "avif": {avif, "avif"},
		"svg": {[]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), ""}, "heic": {heic, ""},
		"text": {[]byte("hello"), ""}, "html": {[]byte("<!doctype html><img src=x>"), ""},
	} {
		k, err := Detect(c.head)
		if c.ext == "" {
			if !errors.Is(err, ErrUnsupported) {
				t.Errorf("%s accepted", name)
			}
			continue
		}
		if err != nil || k.Ext != c.ext {
			t.Errorf("%s: %v %v", name, k, err)
		}
	}
}

func TestIngestLimits(t *testing.T) {
	dir := t.TempDir()
	p := enc(t, "png")
	if _, err := Ingest(bytes.NewReader(p), int64(len(p)-1), dir); !errors.Is(err, ErrTooLarge) {
		t.Errorf("limit-1: %v", err)
	}
	in, err := Ingest(bytes.NewReader(p), int64(len(p)), dir)
	if err != nil || in.Width != 3 || in.Height != 2 || in.Kind.Ext != "png" {
		t.Fatalf("exact limit: %+v %v", in, err)
	}
	in.Cleanup()
	if _, err := Ingest(strings.NewReader(""), 100, dir); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty: %v", err)
	}
	if _, err := Ingest(strings.NewReader("<svg/>"), 100, dir); !errors.Is(err, ErrUnsupported) {
		t.Errorf("svg: %v", err)
	}
	// 15 MB + 1 of a valid PNG prefix is refused, and nothing is left behind.
	big := append(enc(t, "png"), make([]byte, 15<<20)...)
	if _, err := Ingest(bytes.NewReader(big), 15<<20, dir); !errors.Is(err, ErrTooLarge) && !errors.Is(err, ErrUnsupported) {
		t.Errorf("15 MB + 1: %v", err)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 0 {
		t.Errorf("%d temp files left", len(left))
	}
}

func TestParseEXIFGPS(t *testing.T) {
	if d := ParseEXIF(nil); d.GPS || d.Make != "" {
		t.Error("empty EXIF")
	}
	if d := ParseEXIF([]byte("II*\x00\xff\xff\xff\xff")); d.GPS {
		t.Error("bad offset parsed")
	}
}
