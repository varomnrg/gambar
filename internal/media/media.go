// Package media takes in uploads: it detects the type, streams the file through the metadata
// filter into private and public parts, and reads the private photo details. It also makes
// thumbnails and agent previews, which are the only places pixels are decoded.
package media

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif" // decoders for thumbnails and previews
	"image/jpeg"
	_ "image/png"
	"io"
	"os"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/varomnrg/gambar/internal/blocks"
)

// Errors from Ingest, used as API error codes.
var (
	ErrUnsupported = errors.New("unsupported_type")
	ErrTooLarge    = errors.New("too_large")
	ErrEmpty       = errors.New("empty_file")
)

// Kind describes an accepted type.
type Kind struct {
	Ext    string
	MIME   string
	Format blocks.Format
}

var kinds = map[string]Kind{
	"image/png":  {"png", "image/png", blocks.PNG},
	"image/jpeg": {"jpg", "image/jpeg", blocks.JPEG},
	"image/webp": {"webp", "image/webp", blocks.WebP},
	"image/gif":  {"gif", "image/gif", blocks.GIF},
	"image/avif": {"avif", "image/avif", blocks.AVIF},
}

// KindByExt returns the kind for a stored extension.
func KindByExt(ext string) (Kind, bool) {
	for _, k := range kinds {
		if k.Ext == ext {
			return k, true
		}
	}
	return Kind{}, false
}

// Detect returns the kind of a file from its first bytes (content, never the name).
func Detect(head []byte) (Kind, error) {
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		// ISOBMFF: AVIF if the major or a compatible brand is avif/avis.
		size := int(head[0])<<24 | int(head[1])<<16 | int(head[2])<<8 | int(head[3])
		if size >= 16 && size <= len(head) {
			for i := 8; i+4 <= size; i += 4 {
				if i == 12 {
					continue // minor version
				}
				if b := string(head[i : i+4]); b == "avif" || b == "avis" {
					return kinds["image/avif"], nil
				}
			}
		}
		return Kind{}, ErrUnsupported
	}
	switch {
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return kinds["image/png"], nil
	case bytes.HasPrefix(head, []byte("\xff\xd8\xff")):
		return kinds["image/jpeg"], nil
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return kinds["image/webp"], nil
	case bytes.HasPrefix(head, []byte("GIF87a")), bytes.HasPrefix(head, []byte("GIF89a")):
		return kinds["image/gif"], nil
	}
	return Kind{}, ErrUnsupported
}

// Ingested is a filtered upload sitting in temp files, ready to commit.
type Ingested struct {
	Kind      Kind
	Bytes     int64 // public file size
	Width     int
	Height    int
	MetaBytes int64
	Details   Details
	XMP       string
	PubFile   string // temp path of the public file
	MetaFile  string // temp path of the saved metadata ("" when there was none)
}

// Cleanup removes the temp files (after a failed commit).
func (in Ingested) Cleanup() {
	os.Remove(in.PubFile)
	if in.MetaFile != "" {
		os.Remove(in.MetaFile)
	}
}

type limited struct {
	r    io.Reader
	left int64
	over bool
}

func (l *limited) Read(p []byte) (int, error) {
	if l.left <= 0 {
		// One more byte proves the file is over the limit.
		var one [1]byte
		if n, _ := l.r.Read(one[:]); n > 0 {
			l.over = true
		}
		return 0, io.EOF
	}
	if int64(len(p)) > l.left {
		p = p[:l.left]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	return n, err
}

// Ingest streams r (at most limit bytes) into temp files under tmpDir: the public file without
// metadata and the saved metadata blocks. Nothing is decoded; memory does not grow with file size.
func Ingest(r io.Reader, limit int64, tmpDir string) (Ingested, error) {
	lr := &limited{r: r, left: limit}
	br := bufio.NewReaderSize(lr, 64<<10)
	head, _ := br.Peek(512)
	if len(head) == 0 {
		return Ingested{}, ErrEmpty
	}
	k, err := Detect(head)
	if err != nil {
		return Ingested{}, err
	}
	pub, err := os.CreateTemp(tmpDir, "pub-*")
	if err != nil {
		return Ingested{}, err
	}
	meta, err := os.CreateTemp(tmpDir, "meta-*")
	if err != nil {
		pub.Close()
		os.Remove(pub.Name())
		return Ingested{}, err
	}
	in := Ingested{Kind: k, PubFile: pub.Name(), MetaFile: meta.Name()}
	fail := func(e error) (Ingested, error) {
		pub.Close()
		meta.Close()
		in.Cleanup()
		return Ingested{}, e
	}
	pw := bufio.NewWriterSize(pub, 64<<10)
	mw := bufio.NewWriterSize(meta, 16<<10)
	info, err := blocks.Filter(k.Format, br, pw, mw)
	if lr.over {
		return fail(ErrTooLarge)
	}
	if err != nil {
		return fail(fmt.Errorf("%w: %v", ErrUnsupported, err))
	}
	if err := pw.Flush(); err != nil {
		return fail(err)
	}
	if err := mw.Flush(); err != nil {
		return fail(err)
	}
	if lr.over {
		return fail(ErrTooLarge)
	}
	if err := pub.Sync(); err != nil {
		return fail(err)
	}
	st, _ := pub.Stat()
	in.Bytes = st.Size()
	pub.Close()
	meta.Close()
	in.MetaBytes = info.MetaBytes
	if info.MetaBytes == 0 {
		os.Remove(in.MetaFile)
		in.MetaFile = ""
	}
	in.Details = ParseEXIF(info.EXIF)
	if info.Orientation != 0 {
		in.Details.Orientation = info.Orientation
	}
	if len(info.XMP) > 0 {
		x := string(info.XMP)
		if len(x) > 64<<10 {
			x = x[:64<<10]
		}
		in.XMP = x
	}
	if f, err := os.Open(in.PubFile); err == nil {
		if cfg, _, err := image.DecodeConfig(bufio.NewReader(f)); err == nil {
			in.Width, in.Height = cfg.Width, cfg.Height
		}
		f.Close()
	}
	if in.Width == 0 && k.Format == blocks.AVIF {
		in.Width, in.Height = avifSize(in.PubFile)
	}
	return in, nil
}

// Scaled decodes the file at path, applies the EXIF orientation, and returns it scaled so the
// longest side (or the width, when byWidth) is at most max. AVIF is not decodable in pure Go.
func Scaled(path string, orientation, max int, byWidth bool) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	// Refuse decompression bombs: 100 megapixels is far beyond any 15 MB screenshot or photo.
	if cfg.Width*cfg.Height > 100_000_000 {
		return nil, ErrTooLarge
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	src, _, err := image.Decode(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	src = orient(src, orientation)
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	side := w
	if !byWidth && h > w {
		side = h
	}
	if side <= max {
		return src, nil
	}
	nw, nh := w*max/side, h*max/side
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	return dst, nil
}

// WriteJPEG encodes m as JPEG quality q onto a white background (for transparency).
func WriteJPEG(w io.Writer, m image.Image, q int) error {
	b := m.Bounds()
	flat := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(flat, flat.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), m, b.Min, draw.Over)
	return jpeg.Encode(w, flat, &jpeg.Options{Quality: q})
}

// orient applies an EXIF orientation (1–8) to m.
func orient(m image.Image, o int) image.Image {
	if o <= 1 || o > 8 {
		return m
	}
	b := m.Bounds()
	w, h := b.Dx(), b.Dy()
	swap := o >= 5
	dw, dh := w, h
	if swap {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var dx, dy int
			switch o {
			case 2:
				dx, dy = w-1-x, y
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = x, h-1-y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			dst.Set(dx, dy, m.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

// avifSize reads width and height from the AVIF 'ispe' property, or zeros.
func avifSize(path string) (int, int) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	buf := make([]byte, 64<<10)
	n, _ := io.ReadFull(f, buf)
	buf = buf[:n]
	i := bytes.Index(buf, []byte("ispe"))
	if i < 0 || i+16 > len(buf) {
		return 0, 0
	}
	p := buf[i+8:] // skip type and version/flags
	w := int(p[0])<<24 | int(p[1])<<16 | int(p[2])<<8 | int(p[3])
	h := int(p[4])<<24 | int(p[5])<<16 | int(p[6])<<8 | int(p[7])
	return w, h
}
