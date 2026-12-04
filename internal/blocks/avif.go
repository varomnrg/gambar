package blocks

import (
	"bytes"
	"encoding/binary"
	"io"
	"sort"
)

const maxMetaBox = 8 << 20 // the buffered box index (meta) may not be larger than this

// cur is a bounds-checked cursor over a buffer; the first overrun sets bad and later reads return 0.
type cur struct {
	b   []byte
	bad bool
}

func (c *cur) take(n uint64) []byte {
	if c.bad || n > uint64(len(c.b)) {
		c.bad = true
		return nil
	}
	r := c.b[:n]
	c.b = c.b[n:]
	return r
}

// uint reads an n byte big endian integer; n is 0, 1, 2, 4 or 8 (0 gives 0).
func (c *cur) uint(n int) uint64 {
	b := c.take(uint64(n))
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	return v
}

func (c *cur) cstr() string {
	i := bytes.IndexByte(c.b, 0)
	if i < 0 {
		c.bad = true
		return ""
	}
	return string(c.take(uint64(i + 1))[:i])
}

// box reads one box header and returns its type and payload.
func (c *cur) box() (string, []byte) {
	h := c.take(8)
	if h == nil {
		return "", nil
	}
	size := uint64(binary.BigEndian.Uint32(h))
	hl := uint64(8)
	switch size {
	case 1:
		size = c.uint(8)
		hl = 16
	case 0:
		size = uint64(len(c.b)) + hl
	}
	if size < hl {
		c.bad = true
		return "", nil
	}
	return string(h[4:]), c.take(size - hl)
}

type avifItem struct {
	id   uint32
	kind string // "exif" or "xmp"
}

type avifRange struct {
	off, n uint64
	kind   string
}

// parseMeta returns the byte ranges of Exif and XMP items described by a meta box payload.
func parseMeta(p []byte) ([]avifRange, error) {
	c := &cur{b: p}
	c.take(4) // version and flags
	var items []avifItem
	var iloc []byte
	var ilocVer byte
	for len(c.b) > 0 && !c.bad {
		typ, body := c.box()
		if c.bad {
			break
		}
		switch typ {
		case "iinf":
			ic := &cur{b: body}
			ver := ic.uint(1)
			ic.take(3)
			if ver == 0 {
				ic.take(2)
			} else {
				ic.take(4)
			}
			for len(ic.b) > 0 && !ic.bad {
				t, ib := ic.box()
				if t != "infe" || ic.bad {
					continue
				}
				fc := &cur{b: ib}
				v := fc.uint(1)
				fc.take(3)
				if v < 2 {
					continue
				}
				var id uint64
				if v == 2 {
					id = fc.uint(2)
				} else {
					id = fc.uint(4)
				}
				fc.take(2) // protection index
				it := string(fc.take(4))
				fc.cstr() // name
				switch {
				case it == "Exif":
					items = append(items, avifItem{uint32(id), "exif"})
				case it == "mime" && !fc.bad && fc.cstr() == "application/rdf+xml":
					items = append(items, avifItem{uint32(id), "xmp"})
				}
				if fc.bad {
					return nil, ErrMalformed
				}
			}
			if ic.bad {
				return nil, ErrMalformed
			}
		case "iloc":
			iloc = body
			if len(body) > 0 {
				ilocVer = body[0]
			}
		}
	}
	if c.bad {
		return nil, ErrMalformed
	}
	if len(items) == 0 {
		return nil, nil
	}
	if iloc == nil || ilocVer > 2 {
		return nil, ErrMalformed
	}
	lc := &cur{b: iloc}
	lc.take(4)
	sizes := lc.uint(1)
	offSize, lenSize := int(sizes>>4), int(sizes&15)
	sizes = lc.uint(1)
	baseSize, idxSize := int(sizes>>4), 0
	if ilocVer >= 1 {
		idxSize = int(sizes & 15)
	}
	for _, s := range []int{offSize, lenSize, baseSize, idxSize} {
		if s != 0 && s != 4 && s != 8 {
			return nil, ErrMalformed
		}
	}
	var count uint64
	if ilocVer < 2 {
		count = lc.uint(2)
	} else {
		count = lc.uint(4)
	}
	var out []avifRange
	for i := uint64(0); i < count && !lc.bad; i++ {
		var id uint64
		if ilocVer < 2 {
			id = lc.uint(2)
		} else {
			id = lc.uint(4)
		}
		method := uint64(0)
		if ilocVer >= 1 {
			method = lc.uint(2) & 15
		}
		dref := lc.uint(2)
		base := lc.uint(baseSize)
		ext := lc.uint(2)
		kind := ""
		for _, it := range items {
			if uint64(it.id) == id {
				kind = it.kind
			}
		}
		for e := uint64(0); e < ext && !lc.bad; e++ {
			lc.uint(idxSize)
			eo := lc.uint(offSize)
			el := lc.uint(lenSize)
			if kind == "" {
				continue
			}
			if method != 0 || dref != 0 || el == 0 || base+eo < base || base+eo+el < base+eo || base+eo+el >= uint64(maxInt) {
				return nil, ErrMalformed
			}
			out = append(out, avifRange{base + eo, el, kind})
		}
	}
	if lc.bad {
		return nil, ErrMalformed
	}
	sort.Slice(out, func(i, j int) bool { return out[i].off < out[j].off })
	for i := 1; i < len(out); i++ {
		if out[i].off < out[i-1].off+out[i-1].n {
			return nil, ErrMalformed
		}
	}
	return out, nil
}

type zeroWriter struct{ w io.Writer }

var zeros [4096]byte

func (z zeroWriter) writeZeros(n int64) error {
	for n > 0 {
		k := min(n, int64(len(zeros)))
		if _, err := z.w.Write(zeros[:k]); err != nil {
			return err
		}
		n -= k
	}
	return nil
}

// filterAVIF walks top-level boxes up to 'meta', buffers it (the index only), and then streams the
// rest, zeroing the Exif/XMP item bytes in place and copying them to meta.
func filterAVIF(s *src, pub io.Writer, m *metaW, info *Info) error {
	var ranges []avifRange
	sawFtyp := false
	for ranges == nil {
		h, err := s.br.Peek(1)
		if len(h) == 0 && err == io.EOF {
			break // no meta box: nothing to remove
		}
		hdr, err := s.full(8)
		if err != nil {
			return err
		}
		size := int64(binary.BigEndian.Uint32(hdr))
		typ := string(hdr[4:])
		if !sawFtyp && typ != "ftyp" {
			return ErrMalformed
		}
		sawFtyp = true
		if size == 1 {
			ext, err := s.full(8)
			if err != nil {
				return err
			}
			hdr = append(hdr, ext...)
			v := binary.BigEndian.Uint64(ext)
			if v >= uint64(maxInt) {
				return ErrMalformed
			}
			size = int64(v)
		} else if size == 0 {
			pub.Write(hdr)
			return s.rest(pub, nil)
		}
		if size < int64(len(hdr)) {
			return ErrMalformed
		}
		body := size - int64(len(hdr))
		if typ != "meta" {
			pub.Write(hdr)
			if err := s.copyN(pub, body); err != nil {
				return err
			}
			continue
		}
		if body > maxMetaBox {
			return ErrMalformed
		}
		payload, err := s.full(int(body))
		if err != nil {
			return err
		}
		pub.Write(hdr)
		pub.Write(payload)
		r, err := parseMeta(payload)
		if err != nil {
			return err
		}
		if len(r) == 0 {
			return s.rest(pub, nil)
		}
		ranges = r
	}
	zw := zeroWriter{pub}
	for _, r := range ranges {
		if int64(r.off) < s.pos {
			return ErrMalformed // item data before the index: not supported
		}
		if err := s.copyN(pub, int64(r.off)-s.pos); err != nil {
			return err
		}
		if err := m.rec(int64(r.off), int64(r.n), int64(r.n)); err != nil {
			return err
		}
		var c capture
		if err := s.copyN(io.MultiWriter(m.w, &c), int64(r.n)); err != nil {
			return err
		}
		if err := zw.writeZeros(int64(r.n)); err != nil {
			return err
		}
		b := c.bytes()
		if r.kind == "xmp" {
			info.setXMP(b)
		} else if len(b) > 4 {
			// Exif item: 4 byte offset to the TIFF header, then (usually) "Exif\0\0".
			if o := uint64(binary.BigEndian.Uint32(b)); o <= uint64(len(b)-4) {
				info.setEXIF(b[4+o:])
			}
		}
	}
	return s.rest(pub, nil)
}
