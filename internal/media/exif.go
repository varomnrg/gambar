package media

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"time"
)

// Details are the private photo details read from EXIF.
type Details struct {
	Make, Model, Lens string
	TakenAt           time.Time
	GPS               bool
	Lat, Lon          float64
	Orientation       int
}

// Tags read from IFD0, the Exif IFD and the GPS IFD.
const (
	tagMake         = 0x010F
	tagModel        = 0x0110
	tagOrientation  = 0x0112
	tagExifIFD      = 0x8769
	tagGPSIFD       = 0x8825
	tagDateOriginal = 0x9003
	tagLensModel    = 0xA434
	tagGPSLatRef    = 0x0001
	tagGPSLat       = 0x0002
	tagGPSLonRef    = 0x0003
	tagGPSLon       = 0x0004
)

// ParseEXIF reads the few fields gambar keeps from a TIFF-structured EXIF payload (with or without
// the "Exif\0\0" prefix). Malformed data yields whatever was read before the problem; it never panics.
func ParseEXIF(b []byte) (d Details) {
	defer func() {
		if recover() != nil {
			// A corrupt offset table: keep what was read.
		}
	}()
	b = bytes.TrimPrefix(b, []byte("Exif\x00\x00"))
	if len(b) < 8 {
		return d
	}
	var bo binary.ByteOrder
	switch string(b[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return d
	}
	if bo.Uint16(b[2:4]) != 42 {
		return d
	}
	r := tiff{b: b, bo: bo}
	ifd0 := r.ifd(bo.Uint32(b[4:8]))
	d.Make = r.ascii(ifd0[tagMake])
	d.Model = r.ascii(ifd0[tagModel])
	if e, ok := ifd0[tagOrientation]; ok {
		d.Orientation = int(r.short(e))
	}
	if e, ok := ifd0[tagExifIFD]; ok {
		ex := r.ifd(r.long(e))
		d.Lens = r.ascii(ex[tagLensModel])
		if s := r.ascii(ex[tagDateOriginal]); s != "" {
			if t, err := time.Parse("2006:01:02 15:04:05", s); err == nil {
				d.TakenAt = t
			}
		}
	}
	if e, ok := ifd0[tagGPSIFD]; ok {
		g := r.ifd(r.long(e))
		lat, ok1 := r.dms(g[tagGPSLat])
		lon, ok2 := r.dms(g[tagGPSLon])
		if ok1 && ok2 && !math.IsNaN(lat) && !math.IsNaN(lon) {
			if strings.HasPrefix(r.ascii(g[tagGPSLatRef]), "S") {
				lat = -lat
			}
			if strings.HasPrefix(r.ascii(g[tagGPSLonRef]), "W") {
				lon = -lon
			}
			if lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 {
				d.GPS, d.Lat, d.Lon = true, lat, lon
			}
		}
	}
	d.Make, d.Model = clean(d.Make), clean(d.Model)
	d.Lens = clean(d.Lens)
	return d
}

func clean(s string) string {
	s = strings.TrimSpace(strings.TrimRight(s, "\x00 "))
	if len(s) > 100 {
		s = s[:100]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

type entry struct {
	typ   uint16
	count uint32
	value []byte // the 4-byte value field
}

type tiff struct {
	b  []byte
	bo binary.ByteOrder
}

func (t tiff) ifd(off uint32) map[uint16]entry {
	out := map[uint16]entry{}
	if int(off)+2 > len(t.b) {
		return out
	}
	n := int(t.bo.Uint16(t.b[off:]))
	if n > 512 {
		return out
	}
	for i := 0; i < n; i++ {
		p := int(off) + 2 + i*12
		if p+12 > len(t.b) {
			break
		}
		out[t.bo.Uint16(t.b[p:])] = entry{typ: t.bo.Uint16(t.b[p+2:]), count: t.bo.Uint32(t.b[p+4:]), value: t.b[p+8 : p+12]}
	}
	return out
}

func typeSize(typ uint16) int {
	switch typ {
	case 1, 2, 6, 7:
		return 1
	case 3, 8:
		return 2
	case 4, 9, 11:
		return 4
	case 5, 10, 12:
		return 8
	}
	return 0
}

// data returns an entry's bytes, inline or at its offset.
func (t tiff) data(e entry) []byte {
	size := typeSize(e.typ) * int(e.count)
	if size <= 0 || size > 1<<16 {
		return nil
	}
	if size <= 4 {
		return e.value[:size]
	}
	off := int(t.bo.Uint32(e.value))
	if off < 0 || off+size > len(t.b) {
		return nil
	}
	return t.b[off : off+size]
}

func (t tiff) ascii(e entry) string {
	if e.typ != 2 {
		return ""
	}
	return string(bytes.TrimRight(t.data(e), "\x00"))
}

func (t tiff) short(e entry) uint16 {
	if e.typ != 3 {
		return 0
	}
	return t.bo.Uint16(e.value)
}

func (t tiff) long(e entry) uint32 {
	if e.typ != 4 && e.typ != 13 {
		return 0
	}
	return t.bo.Uint32(e.value)
}

// dms reads three RATIONALs (degrees, minutes, seconds) as decimal degrees.
func (t tiff) dms(e entry) (float64, bool) {
	if e.typ != 5 || e.count != 3 {
		return 0, false
	}
	b := t.data(e)
	if len(b) != 24 {
		return 0, false
	}
	var v [3]float64
	for i := range v {
		num, den := t.bo.Uint32(b[i*8:]), t.bo.Uint32(b[i*8+4:])
		if den == 0 {
			return 0, false
		}
		v[i] = float64(num) / float64(den)
	}
	return v[0] + v[1]/60 + v[2]/3600, true
}
