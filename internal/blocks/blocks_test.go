package blocks

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"runtime"
	"testing"

	"golang.org/x/image/webp"
)

// ---- fixture helpers ----

func testImage() *image.NRGBA {
	im := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			im.Set(x, y, color.NRGBA{uint8(x * 16), uint8(y * 16), uint8(x * y), 255})
		}
	}
	return im
}

// tiffExif builds a little endian TIFF with Orientation and a GPS IFD pointer (GPS IFD with a
// latitude ref tag), the shape of a real camera Exif.
func tiffExif(orient int) []byte {
	var b bytes.Buffer
	le := binary.LittleEndian
	w := func(v any) { binary.Write(&b, le, v) }
	b.WriteString("II")
	w(uint16(42))
	w(uint32(8))
	w(uint16(2)) // IFD0 with 2 entries at 8
	w(uint16(0x0112))
	w(uint16(3))
	w(uint32(1))
	w(uint16(orient))
	w(uint16(0))
	w(uint16(0x8825)) // GPS IFD pointer
	w(uint16(4))
	w(uint32(1))
	w(uint32(8 + 2 + 24 + 4)) // right after IFD0
	w(uint32(0))
	w(uint16(1)) // GPS IFD, one entry
	w(uint16(1)) // GPSLatitudeRef
	w(uint16(2))
	w(uint32(2))
	b.WriteString("N\x00\x00\x00")
	w(uint32(0))
	return b.Bytes()
}

const xmpText = `<x:xmpmeta xmlns:x="adobe:ns:meta/">SECRET-XMP-TEXT</x:xmpmeta>`

var iccProfile = bytes.Repeat([]byte("ICCDATA!"), 20)

func seg(code byte, payload []byte) []byte {
	b := []byte{0xFF, code, 0, 0}
	binary.BigEndian.PutUint16(b[2:], uint16(len(payload)+2))
	return append(b, payload...)
}

func jpegFixture(t *testing.T) []byte {
	var enc bytes.Buffer
	if err := jpeg.Encode(&enc, testImage(), nil); err != nil {
		t.Fatal(err)
	}
	e := enc.Bytes()
	var out bytes.Buffer
	out.Write(e[:2]) // SOI
	out.Write(seg(0xE1, append([]byte("Exif\x00\x00"), tiffExif(6)...)))
	out.Write(seg(0xE1, append([]byte("http://ns.adobe.com/xap/1.0/\x00"), xmpText...)))
	out.Write(seg(0xED, append([]byte("Photoshop 3.0\x00"), "8BIM-iptc"...)))
	out.Write(seg(0xFE, []byte("secret comment")))
	out.Write(seg(0xE2, append([]byte("ICC_PROFILE\x00\x01\x01"), iccProfile...)))
	out.Write(e[2:])
	return out.Bytes()
}

func chunk(typ string, data []byte) []byte {
	b := make([]byte, 8, 12+len(data))
	binary.BigEndian.PutUint32(b, uint32(len(data)))
	copy(b[4:], typ)
	b = append(b, data...)
	return binary.BigEndian.AppendUint32(b, crc32.ChecksumIEEE(b[4:]))
}

func pngFixture(t *testing.T) []byte {
	var enc bytes.Buffer
	if err := png.Encode(&enc, testImage()); err != nil {
		t.Fatal(err)
	}
	e := enc.Bytes()
	var out bytes.Buffer
	out.Write(e[:8+25]) // signature + IHDR
	out.Write(chunk("eXIf", tiffExif(6)))
	out.Write(chunk("tEXt", []byte("Comment\x00secret text")))
	out.Write(chunk("iTXt", append([]byte("XML:com.adobe.xmp\x00\x00\x00\x00\x00"), xmpText...)))
	out.Write(chunk("tIME", make([]byte, 7)))
	out.Write(chunk("zTXt", []byte("zkey\x00\x00zzz")))
	out.Write(chunk("iCCP", append([]byte("icc\x00\x00"), iccProfile...)))
	out.Write(e[8+25:])
	return out.Bytes()
}

func gifFixture(t *testing.T) []byte {
	var enc bytes.Buffer
	pal := color.Palette{color.Black, color.White, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 255, 0, 255}}
	im := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
	for i := range im.Pix {
		im.Pix[i] = uint8(i % 4)
	}
	if err := gif.EncodeAll(&enc, &gif.GIF{Image: []*image.Paletted{im, im}, Delay: []int{5, 5}, LoopCount: 0}); err != nil {
		t.Fatal(err)
	}
	e := enc.Bytes()
	// Header (13) + global palette if any; extensions go right after.
	hl := 13
	if e[10]&0x80 != 0 {
		hl += 3 << (e[10]&7 + 1)
	}
	var out bytes.Buffer
	out.Write(e[:hl])
	subs := func(b []byte) []byte { return append(append([]byte{byte(len(b))}, b...), 0) }
	out.Write(append([]byte{0x21, 0xFE}, subs([]byte("gif secret comment"))...))
	out.Write(append(append([]byte{0x21, 0xFF, 11}, "XMP DataXMP"...), xmpTrailer(xmpText)...))
	out.Write(e[hl:])
	return out.Bytes()
}

// xmpTrailer is the packet followed by the 258 byte magic trailer that makes it parse as sub-blocks.
func xmpTrailer(p string) []byte {
	b := []byte(p)
	b = append(b, 0x01)
	for i := 255; i >= 0; i-- {
		b = append(b, byte(i))
	}
	return append(b, 0)
}

// bitWriter writes bits least significant first, as VP8L does.
type bitWriter struct {
	b    []byte
	nbit uint
}

func (w *bitWriter) put(v uint32, n uint) {
	for i := uint(0); i < n; i++ {
		if w.nbit%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>i&1) << (w.nbit % 8)
		w.nbit++
	}
}

// vp8l1x1 builds a 1x1 lossless bitstream whose only pixel is argb (all five prefix codes
// have one symbol, so the pixel data takes zero bits).
func vp8l1x1(r, g, b, a byte) []byte {
	w := &bitWriter{}
	w.put(0x2F, 8)
	w.put(0, 14) // width-1
	w.put(0, 14) // height-1
	w.put(1, 1)  // alpha used
	w.put(0, 3)  // version
	w.put(0, 1)  // no transform
	w.put(0, 1)  // no colour cache
	w.put(0, 1)  // no meta prefix image
	for _, sym := range []byte{g, r, b, a} {
		w.put(1, 1) // simple code
		w.put(0, 1) // one symbol
		w.put(1, 1) // 8 bit symbol
		w.put(uint32(sym), 8)
	}
	w.put(1, 1) // distance code: simple, one symbol 0 (1 bit)
	w.put(0, 1)
	w.put(0, 1)
	w.put(0, 1)
	return w.b
}

func riffChunk(typ string, data []byte) []byte {
	b := append([]byte(typ), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(data)))
	b = append(b, data...)
	if len(data)%2 == 1 {
		b = append(b, 0)
	}
	return b
}

func riff(chunks ...[]byte) []byte {
	body := []byte("WEBP")
	for _, c := range chunks {
		body = append(body, c...)
	}
	b := []byte("RIFF\x00\x00\x00\x00")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(body)))
	return append(b, body...)
}

func vp8x(flags byte) []byte {
	d := make([]byte, 10)
	d[0] = flags
	return riffChunk("VP8X", d) // 1x1 canvas (width-1 = height-1 = 0)
}

func webpFixture(t *testing.T) []byte {
	return riff(vp8x(0x20|0x08|0x04), riffChunk("ICCP", iccProfile),
		riffChunk("VP8L", vp8l1x1(10, 200, 30, 255)),
		riffChunk("EXIF", tiffExif(6)), riffChunk("XMP ", []byte(xmpText)))
}

func box(typ string, parts ...[]byte) []byte {
	b := make([]byte, 8)
	copy(b[4:], typ)
	for _, p := range parts {
		b = append(b, p...)
	}
	binary.BigEndian.PutUint32(b, uint32(len(b)))
	return b
}

func be(n int, v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b[8-n:]
}

var avifExifItem = append([]byte{0, 0, 0, 0}, append([]byte("Exif\x00\x00"), tiffExif(6)...)...)

// avifFixture builds ftyp, meta (hdlr, iinf with av01 + Exif + XMP items, iloc v1 with 4 byte
// offsets and lengths), then mdat holding the av1 data, Exif item and XMP item.
func avifFixture(t *testing.T, version byte) []byte {
	av1 := bytes.Repeat([]byte{0xAB}, 100)
	xmp := []byte(xmpText)
	infe := func(id int, typ string, extra string) []byte {
		p := []byte{2, 0, 0, 0}
		p = append(p, be(2, uint64(id))...)
		p = append(p, 0, 0)
		p = append(p, typ...)
		p = append(p, 0)
		p = append(p, extra...)
		return box("infe", p)
	}
	iinf := box("iinf", []byte{0, 0, 0, 0, 0, 3}, infe(1, "av01", ""), infe(2, "Exif", ""),
		infe(3, "mime", "application/rdf+xml\x00"))
	ftyp := box("ftyp", []byte("avif\x00\x00\x00\x00avif"))
	hdlr := box("hdlr", make([]byte, 20))
	// iloc: sizes depend on version; the offsets need the final meta size, so build twice.
	build := func(base uint64) []byte {
		p := []byte{version, 0, 0, 0, 0x44, 0x00} // offset size 4, length size 4, base size 0
		if version == 0 {
			p = []byte{version, 0, 0, 0, 0x44, 0x40} // base offset size 4
		}
		if version == 2 {
			p = append(p, be(4, 3)...)
		} else {
			p = append(p, be(2, 3)...)
		}
		item := func(id int, off, n int) {
			if version == 2 {
				p = append(p, be(4, uint64(id))...)
			} else {
				p = append(p, be(2, uint64(id))...)
			}
			if version >= 1 {
				p = append(p, 0, 0) // construction method 0
			}
			p = append(p, 0, 0) // data reference index
			if version == 0 {
				p = append(p, be(4, base)...)
				p = append(p, 0, 1, byte(off>>24), byte(off>>16), byte(off>>8), byte(off))
			} else {
				p = append(p, 0, 1)
				p = append(p, be(4, base+uint64(off))...)
			}
			p = append(p, be(4, uint64(n))...)
		}
		item(1, 0, len(av1))
		item(2, len(av1), len(avifExifItem))
		item(3, len(av1)+len(avifExifItem), len(xmp))
		return box("iloc", p)
	}
	meta := func(base uint64) []byte { return box("meta", []byte{0, 0, 0, 0}, hdlr, iinf, build(base)) }
	base := uint64(len(ftyp) + len(meta(0)) + 8)
	base0 := base
	if version == 0 {
		base0 = base
	}
	return bytes.Join([][]byte{ftyp, meta(base0), box("mdat", av1, avifExifItem, xmp)}, nil)
}

// ---- helpers ----

func run(t *testing.T, f Format, orig []byte) (pub, meta []byte, info Info) {
	t.Helper()
	var p, m bytes.Buffer
	info, err := Filter(f, bytes.NewReader(orig), &p, &m)
	if err != nil {
		t.Fatalf("Filter: %v", err)
	}
	if info.MetaBytes < 0 {
		t.Fatal("negative MetaBytes")
	}
	return p.Bytes(), m.Bytes(), info
}

func rebuilt(t *testing.T, f Format, pub, meta []byte) []byte {
	t.Helper()
	var d bytes.Buffer
	if err := Rebuild(f, bytes.NewReader(pub), bytes.NewReader(meta), &d); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	return d.Bytes()
}

func noneOf(t *testing.T, name string, pub []byte, sigs ...string) {
	t.Helper()
	for _, s := range sigs {
		if bytes.Contains(pub, []byte(s)) {
			t.Errorf("%s: public file still contains %q", name, s)
		}
	}
}

func samePixels(t *testing.T, a, b image.Image) {
	t.Helper()
	if a.Bounds() != b.Bounds() {
		t.Fatalf("bounds differ: %v vs %v", a.Bounds(), b.Bounds())
	}
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			ar, ag, ab, aa := a.At(x, y).RGBA()
			br, bg, bb, ba := b.At(x, y).RGBA()
			if ar != br || ag != bg || ab != bb || aa != ba {
				t.Fatalf("pixel %d,%d differs", x, y)
			}
		}
	}
}

// ---- per-format tests ----

func TestJPEG(t *testing.T) {
	orig := jpegFixture(t)
	pub, meta, info := run(t, JPEG, orig)
	noneOf(t, "jpeg", pub, "Exif\x00\x00GPS", "http://ns.adobe.com/xap", "Photoshop 3.0", "secret comment", "SECRET-XMP")
	if !bytes.Contains(pub, append([]byte("ICC_PROFILE\x00\x01\x01"), iccProfile...)) {
		t.Error("ICC profile lost")
	}
	// Orientation-only Exif: present, value 6, no GPS tag (0x8825), no GPS data.
	i := bytes.Index(pub, []byte("Exif\x00\x00"))
	if i < 0 {
		t.Fatal("no orientation Exif block")
	}
	ob := orientationBlock(6)
	if !bytes.Contains(pub, ob) || orientation(ob[10:]) != 6 {
		t.Error("orientation block wrong")
	}
	if bytes.Contains(pub, []byte{0x88, 0x25}) || bytes.Contains(pub, []byte{0x25, 0x88}) && bytes.Contains(pub, []byte("N\x00\x00\x00")) {
		t.Error("GPS tag still present")
	}
	if info.Orientation != 6 || !bytes.Equal(info.EXIF, tiffExif(6)) || string(info.XMP) != xmpText {
		t.Errorf("info wrong: orientation %d, exif %d bytes, xmp %q", info.Orientation, len(info.EXIF), info.XMP)
	}
	if info.MetaBytes == 0 {
		t.Error("MetaBytes zero")
	}
	a, err := jpeg.Decode(bytes.NewReader(orig))
	if err != nil {
		t.Fatal(err)
	}
	b, err := jpeg.Decode(bytes.NewReader(pub))
	if err != nil {
		t.Fatal(err)
	}
	samePixels(t, a, b)
	if !bytes.Equal(rebuilt(t, JPEG, pub, meta), orig) {
		t.Error("rebuild differs")
	}
	// Orientation 1: nothing is inserted.
	o1 := bytes.Replace(orig, tiffExif(6), tiffExif(1), 1)
	pub1, meta1, _ := run(t, JPEG, o1)
	if bytes.Contains(pub1, []byte("Exif\x00\x00")) {
		t.Error("orientation 1 should leave no Exif")
	}
	if !bytes.Equal(rebuilt(t, JPEG, pub1, meta1), o1) {
		t.Error("rebuild (orientation 1) differs")
	}
}

func TestPNG(t *testing.T) {
	orig := pngFixture(t)
	pub, meta, info := run(t, PNG, orig)
	noneOf(t, "png", pub, "eXIf", "tEXt", "iTXt", "zTXt", "tIME", "Comment\x00", "SECRET-XMP")
	if !bytes.Contains(pub, append([]byte("icc\x00\x00"), iccProfile...)) {
		t.Error("iCCP lost")
	}
	if info.Orientation != 0 && info.Orientation != 6 || !bytes.Equal(info.EXIF, tiffExif(6)) || string(info.XMP) != xmpText {
		t.Errorf("info wrong: %d %q", info.Orientation, info.XMP)
	}
	a, err := png.Decode(bytes.NewReader(orig))
	if err != nil {
		t.Fatal(err)
	}
	b, err := png.Decode(bytes.NewReader(pub))
	if err != nil {
		t.Fatal(err)
	}
	samePixels(t, a, b)
	if !bytes.Equal(rebuilt(t, PNG, pub, meta), orig) {
		t.Error("rebuild differs")
	}
}

func TestGIF(t *testing.T) {
	orig := gifFixture(t)
	pub, meta, info := run(t, GIF, orig)
	noneOf(t, "gif", pub, "gif secret comment", "XMP DataXMP", "SECRET-XMP")
	if !bytes.Contains(pub, []byte("NETSCAPE2.0")) {
		t.Error("NETSCAPE extension lost (or not in fixture)")
	}
	if string(info.XMP) != xmpText {
		t.Errorf("xmp %q", info.XMP)
	}
	a, err := gif.DecodeAll(bytes.NewReader(orig))
	if err != nil {
		t.Fatal(err)
	}
	b, err := gif.DecodeAll(bytes.NewReader(pub))
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Image) != len(b.Image) {
		t.Fatal("frame count differs")
	}
	for i := range a.Image {
		samePixels(t, a.Image[i], b.Image[i])
	}
	if !bytes.Equal(rebuilt(t, GIF, pub, meta), orig) {
		t.Error("rebuild differs")
	}
}

func TestWebP(t *testing.T) {
	orig := webpFixture(t)
	want, err := webp.Decode(bytes.NewReader(orig))
	if err != nil {
		t.Fatalf("fixture does not decode: %v", err)
	}
	if r, g, b, _ := want.At(0, 0).RGBA(); r>>8 != 10 || g>>8 != 200 || b>>8 != 30 {
		t.Fatalf("fixture pixel wrong: %v", want.At(0, 0))
	}
	for _, seekable := range []bool{true, false} {
		var rd io.Reader = bytes.NewReader(orig)
		if !seekable {
			rd = struct{ io.Reader }{rd} // hide Seek
		}
		var p, m bytes.Buffer
		info, err := Filter(WebP, rd, &p, &m)
		if err != nil {
			t.Fatal(err)
		}
		pub := p.Bytes()
		noneOf(t, "webp", pub, "EXIF", "XMP ", "SECRET-XMP")
		if !bytes.Contains(pub, []byte("ICCP")) {
			t.Error("ICCP lost")
		}
		if seekable {
			if int(binary.LittleEndian.Uint32(pub[4:]))+8 != len(pub) {
				t.Error("RIFF size not fixed")
			}
			if pub[20]&(vp8xExif|vp8xXMP) != 0 {
				t.Error("VP8X flags not cleared")
			}
		}
		if info.Orientation != 6 || string(info.XMP) != xmpText {
			t.Errorf("info wrong %d %q", info.Orientation, info.XMP)
		}
		got, err := webp.Decode(bytes.NewReader(pub))
		if err != nil {
			t.Fatalf("public does not decode (seekable=%v): %v", seekable, err)
		}
		samePixels(t, want, got)
		if !bytes.Equal(rebuilt(t, WebP, pub, m.Bytes()), orig) {
			t.Errorf("rebuild differs (seekable=%v)", seekable)
		}
	}
}

func TestAVIF(t *testing.T) {
	for _, v := range []byte{0, 1, 2} {
		orig := avifFixture(t, v)
		pub, meta, info := run(t, AVIF, orig)
		if len(pub) != len(orig) {
			t.Fatalf("v%d: length changed", v)
		}
		noneOf(t, "avif", pub, "Exif\x00\x00II", "SECRET-XMP")
		i := bytes.Index(orig, avifExifItem)
		if i < 0 {
			t.Fatal("fixture lacks exif item")
		}
		if !bytes.Equal(pub[i:i+len(avifExifItem)], make([]byte, len(avifExifItem))) {
			t.Errorf("v%d: Exif range not zeroed", v)
		}
		if !bytes.Contains(pub, bytes.Repeat([]byte{0xAB}, 100)) {
			t.Error("image data damaged")
		}
		if info.Orientation != 6 || string(info.XMP) != xmpText {
			t.Errorf("v%d: info %d %q", v, info.Orientation, info.XMP)
		}
		if !bytes.Equal(rebuilt(t, AVIF, pub, meta), orig) {
			t.Errorf("v%d: rebuild differs", v)
		}
	}
}

// ---- cross-format tests ----

func plainFixtures(t *testing.T) map[Format][]byte {
	var j, p, g bytes.Buffer
	jpeg.Encode(&j, testImage(), nil)
	png.Encode(&p, testImage())
	gif.Encode(&g, testImage(), nil)
	av := avifFixture(t, 1)
	// An AVIF without Exif or XMP items: only av01.
	plainAV := bytes.Replace(av, []byte("Exif"), []byte("grid"), 1)
	plainAV = bytes.Replace(plainAV, []byte("mime"), []byte("av01"), 1)
	return map[Format][]byte{
		JPEG: j.Bytes(), PNG: p.Bytes(), GIF: g.Bytes(),
		WebP: riff(riffChunk("VP8L", vp8l1x1(1, 2, 3, 255))), AVIF: plainAV,
	}
}

func TestNoMetadataPassThrough(t *testing.T) {
	for f, orig := range plainFixtures(t) {
		pub, meta, info := run(t, f, orig)
		if !bytes.Equal(pub, orig) {
			t.Errorf("%s: pass-through changed bytes", f)
		}
		if string(meta) != metaMagic || info.MetaBytes != 0 || info.EXIF != nil || info.XMP != nil {
			t.Errorf("%s: meta should hold only the header, got %d bytes, info %+v", f, len(meta), info)
		}
		if !bytes.Equal(rebuilt(t, f, pub, meta), orig) {
			t.Errorf("%s: rebuild differs", f)
		}
	}
}

func TestTruncatedIsMalformed(t *testing.T) {
	fixtures := map[Format][]byte{
		JPEG: jpegFixture(t), PNG: pngFixture(t), GIF: gifFixture(t),
		WebP: webpFixture(t), AVIF: avifFixture(t, 1),
	}
	for f, orig := range fixtures {
		for n := 0; n < len(orig); n++ {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("%s cut at %d: panic %v", f, n, r)
					}
				}()
				_, err := Filter(f, bytes.NewReader(orig[:n]), io.Discard, io.Discard)
				if n == len(orig) {
					return
				}
				// A cut may fall at a point that still forms a valid file for the lenient
				// formats (PNG after IEND, AVIF before meta ends is not valid), so only demand
				// that any error be ErrMalformed.
				if err != nil && !errors.Is(err, ErrMalformed) {
					t.Fatalf("%s cut at %d: %v", f, n, err)
				}
			}()
		}
		// Any cut inside the structure of JPEG, PNG, GIF and WebP is an error.
		if f != AVIF {
			for _, n := range []int{0, 1, 5, len(orig) / 2, len(orig) - 1} {
				if _, err := Filter(f, bytes.NewReader(orig[:n]), io.Discard, io.Discard); !errors.Is(err, ErrMalformed) {
					t.Errorf("%s cut at %d: err = %v, want ErrMalformed", f, n, err)
				}
			}
		}
		garbage := bytes.Repeat([]byte("garbage!"), 50)
		if _, err := Filter(f, bytes.NewReader(garbage), io.Discard, io.Discard); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s garbage: err = %v", f, err)
		}
	}
}

// countReader serves n bytes of generated data after a prefix and tracks the largest single read.
type countReader struct {
	prefix []byte
	suffix []byte
	zeros  int
	pos    int
}

func (c *countReader) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	if c.zeros > 0 {
		n := min(len(p), c.zeros)
		clear(p[:n])
		c.zeros -= n
		return n, nil
	}
	if len(c.suffix) > 0 {
		n := copy(p, c.suffix)
		c.suffix = c.suffix[n:]
		return n, nil
	}
	return 0, io.EOF
}

type discardCount struct{ n int64 }

func (d *discardCount) Write(p []byte) (int, error) { d.n += int64(len(p)); return len(p), nil }

func TestStreamingMemory(t *testing.T) {
	const size = 15 << 20
	prefix := []byte{0xFF, 0xD8}
	prefix = append(prefix, seg(0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))...)
	prefix = append(prefix, seg(0xDA, []byte{1, 1, 0, 0, 63, 0})...)
	r := &countReader{prefix: prefix, zeros: size, suffix: []byte{0xFF, 0xD9}}
	var out discardCount
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	peak := uint64(0)
	// Sample the heap while running through a wrapper writer.
	w := writerFunc(func(p []byte) (int, error) {
		if out.n%(1<<20) < int64(len(p)) {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc)
		}
		return out.Write(p)
	})
	if _, err := Filter(JPEG, r, w, io.Discard); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if out.n < size {
		t.Fatalf("only %d bytes written", out.n)
	}
	if peak > before.HeapAlloc && peak-before.HeapAlloc > 2<<20 {
		t.Errorf("heap grew by %d bytes while streaming", peak-before.HeapAlloc)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > before.HeapAlloc && after.HeapAlloc-before.HeapAlloc > 2<<20 {
		t.Errorf("heap growth %d after run", after.HeapAlloc-before.HeapAlloc)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
