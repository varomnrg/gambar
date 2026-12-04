package blocks

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Format names an image container format.
type Format string

// Supported formats.
const (
	PNG  Format = "png"
	JPEG Format = "jpeg"
	WebP Format = "webp"
	GIF  Format = "gif"
	AVIF Format = "avif"
)

// ErrMalformed reports a structurally invalid (or truncated) file of the stated format.
var ErrMalformed = errors.New("malformed image")

// Info is what Filter learned.
type Info struct {
	MetaBytes   int64  // bytes of removed block data written to meta (excluding headers)
	Orientation int    // EXIF orientation 1..8, 0 if unknown or none
	EXIF        []byte // raw TIFF-structured EXIF payload, capped at 256 KB, else nil
	XMP         []byte // raw XMP packet, capped at 256 KB, else nil
}

// Meta stream layout: magic "GMB1", then records until EOF. Each record is
//
//	origOffset uint64 | origLen uint64 | pubLen uint64 | origLen bytes
//
// (big endian). It says: the bytes [origOffset, origOffset+origLen) of the original file are the
// record's bytes; in the public file they were replaced by pubLen bytes (0 for a removed block,
// origLen for a zeroed or patched range, something else for a synthetic replacement).
// Records are in ascending origOffset order and never overlap. Rebuild undoes them in order.
// (The three-field header is one field more than a bare {offset,length,bytes}; the extra pubLen is
// what lets one mechanism undo removals, in-place patches and synthetic insertions alike.)
const (
	metaMagic = "GMB1"
	capInfo   = 256 << 10 // cap on Info.EXIF / Info.XMP
	bufSize   = 64 << 10
	maxInt    = int64(1) << 62
)

// src reads the original file, counts the position, and maps early EOF to ErrMalformed.
// Callers that need to see a real end of file use atEOF or rest.
type src struct {
	br  *bufio.Reader
	pos int64
}

func newSrc(r io.Reader) *src { return &src{br: bufio.NewReaderSize(r, bufSize)} }

func (s *src) Read(p []byte) (int, error) {
	n, err := s.br.Read(p)
	s.pos += int64(n)
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		err = ErrMalformed
	}
	return n, err
}

func (s *src) full(n int) ([]byte, error) {
	b := make([]byte, n)
	_, err := io.ReadFull(s, b)
	return b, err
}

func (s *src) readByte() (byte, error) {
	c, err := s.br.ReadByte()
	if err == nil {
		s.pos++
	} else if err == io.EOF {
		err = ErrMalformed
	}
	return c, err
}

// copyN copies exactly n bytes of the original to w.
func (s *src) copyN(w io.Writer, n int64) error {
	_, err := io.CopyN(w, s, n)
	return err
}

// rest copies everything up to EOF to w. tail, if not nil, receives the last two bytes seen.
func (s *src) rest(w io.Writer, tail *[2]byte) error {
	buf := make([]byte, bufSize)
	for {
		n, err := s.br.Read(buf)
		if n > 0 {
			s.pos += int64(n)
			if tail != nil {
				if n >= 2 {
					tail[0], tail[1] = buf[n-2], buf[n-1]
				} else {
					tail[0], tail[1] = tail[1], buf[0]
				}
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// metaW writes the meta stream.
type metaW struct {
	w       *bufio.Writer
	n       int64
	started bool
}

func (m *metaW) magic() error {
	if m.started {
		return nil
	}
	m.started = true
	_, err := m.w.WriteString(metaMagic)
	return err
}

// rec starts a record; the caller then writes exactly origLen bytes to m.w.
func (m *metaW) rec(off, origLen, pubLen int64) error {
	if err := m.magic(); err != nil {
		return err
	}
	var h [24]byte
	binary.BigEndian.PutUint64(h[0:], uint64(off))
	binary.BigEndian.PutUint64(h[8:], uint64(origLen))
	binary.BigEndian.PutUint64(h[16:], uint64(pubLen))
	m.n += origLen
	_, err := m.w.Write(h[:])
	return err
}

func (m *metaW) recBytes(off int64, orig []byte, pubLen int64) error {
	if err := m.rec(off, int64(len(orig)), pubLen); err != nil {
		return err
	}
	_, err := m.w.Write(orig)
	return err
}

// capture collects up to capInfo bytes; past that it reports nil.
type capture struct {
	buf  []byte
	over bool
}

func (c *capture) Write(p []byte) (int, error) {
	if len(c.buf)+len(p) > capInfo {
		c.over = true
	} else if !c.over {
		c.buf = append(c.buf, p...)
	}
	return len(p), nil
}

func (c *capture) bytes() []byte {
	if c.over || len(c.buf) == 0 {
		return nil
	}
	return c.buf
}

// setEXIF records raw EXIF (a leading "Exif\0\0" is dropped) and its orientation.
func (i *Info) setEXIF(b []byte) {
	b = bytes.TrimPrefix(b, []byte("Exif\x00\x00"))
	if i.EXIF != nil || len(b) == 0 || len(b) > capInfo {
		return
	}
	i.EXIF = append([]byte(nil), b...)
	i.Orientation = orientation(b)
}

func (i *Info) setXMP(b []byte) {
	if i.XMP == nil && len(b) > 0 && len(b) <= capInfo {
		i.XMP = append([]byte(nil), b...)
	}
}

// orientation reads the Orientation tag from IFD0 of a TIFF block; 0 if absent or invalid.
func orientation(t []byte) int {
	if len(t) < 8 {
		return 0
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(t[2:]) != 42 {
		return 0
	}
	ifd := uint64(bo.Uint32(t[4:]))
	if ifd+2 > uint64(len(t)) {
		return 0
	}
	n := uint64(bo.Uint16(t[ifd:]))
	for i := uint64(0); i < n; i++ {
		e := ifd + 2 + 12*i
		if e+12 > uint64(len(t)) {
			return 0
		}
		if bo.Uint16(t[e:]) == 0x0112 && bo.Uint16(t[e+2:]) == 3 {
			if v := int(bo.Uint16(t[e+8:])); v >= 1 && v <= 8 {
				return v
			}
			return 0
		}
	}
	return 0
}

// Filter copies src to pub without metadata and writes the removed blocks, with positions, to meta.
// It returns ErrMalformed for a structurally invalid or truncated file of that format.
//
// Per-format notes:
//   - JPEG: the data after SOS must end with EOI. An orientation-only Exif segment replaces the
//     first removed Exif segment in place (not necessarily right after APP0).
//   - WebP: the RIFF size must change when chunks are removed, but it sits before them. If src is an
//     io.Seeker, the chunk headers are pre-scanned (seeking over the payloads, then back to the
//     start) so the new size is known. Otherwise each removed chunk is replaced by
//     a zero-filled JUNK chunk of the same size (valid WebP, size unchanged, file not smaller).
//   - AVIF: streams; the 'meta' box must come before the Exif/XMP item data (the usual layout), else
//     ErrMalformed. Removed item bytes are zeroed in place, so all offsets stay valid.
func Filter(f Format, src io.Reader, pub, meta io.Writer) (Info, error) {
	var info Info
	removed := int64(-1) // WebP: bytes the filter will remove, -1 if not known up front
	if f == WebP {
		var err error
		if removed, err = prescanWebP(src); err != nil {
			return info, err
		}
	}
	s := newSrc(src)
	p := bufio.NewWriterSize(pub, bufSize)
	m := &metaW{w: bufio.NewWriterSize(meta, bufSize)}
	var err error
	switch f {
	case JPEG:
		err = filterJPEG(s, p, m, &info)
	case PNG:
		err = filterPNG(s, p, m, &info)
	case GIF:
		err = filterGIF(s, p, m, &info)
	case WebP:
		err = filterWebP(s, p, m, &info, removed)
	case AVIF:
		err = filterAVIF(s, p, m, &info)
	default:
		err = fmt.Errorf("blocks: unknown format %q", f)
	}
	if err == nil {
		err = m.magic()
	}
	if err == nil {
		err = p.Flush()
	}
	if err == nil {
		err = m.w.Flush()
	}
	info.MetaBytes = m.n
	return info, err
}

// Rebuild writes the original file to dst from the public file and the meta written by Filter.
func Rebuild(f Format, pub, meta io.Reader, dst io.Writer) error {
	switch f {
	case JPEG, PNG, GIF, WebP, AVIF:
	default:
		return fmt.Errorf("blocks: unknown format %q", f)
	}
	mr := bufio.NewReaderSize(meta, bufSize)
	pr := bufio.NewReaderSize(pub, bufSize)
	w := bufio.NewWriterSize(dst, bufSize)
	var magic [4]byte
	if _, err := io.ReadFull(mr, magic[:]); err != nil || string(magic[:]) != metaMagic {
		return ErrMalformed
	}
	cp := func(from io.Reader, n int64) error {
		_, err := io.CopyN(w, from, n)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			err = ErrMalformed
		}
		return err
	}
	var orig int64 // original-file position reached
	for {
		var h [24]byte
		if n, err := io.ReadFull(mr, h[:]); err != nil {
			if n == 0 && err == io.EOF {
				break
			}
			return ErrMalformed
		}
		off := binary.BigEndian.Uint64(h[0:])
		oLen := binary.BigEndian.Uint64(h[8:])
		pLen := binary.BigEndian.Uint64(h[16:])
		if off >= uint64(maxInt) || oLen >= uint64(maxInt) || pLen >= uint64(maxInt) || int64(off) < orig {
			return ErrMalformed
		}
		if err := cp(pr, int64(off)-orig); err != nil {
			return err
		}
		if n, err := io.CopyN(io.Discard, pr, int64(pLen)); err != nil || n != int64(pLen) {
			return ErrMalformed
		}
		if err := cp(mr, int64(oLen)); err != nil {
			return err
		}
		orig = int64(off + oLen)
	}
	if _, err := io.Copy(w, pr); err != nil {
		return err
	}
	return w.Flush()
}
