package blocks

import (
	"encoding/binary"
	"io"
)

const (
	vp8xExif = 0x08
	vp8xXMP  = 0x04
)

func webpRemovable(t string) bool { return t == "EXIF" || t == "XMP " }

// prescanWebP returns how many bytes the EXIF and XMP chunks (headers and padding included) take,
// by walking chunk headers with Seek. It returns -1 without reading if r cannot seek.
func prescanWebP(r io.Reader) (int64, error) {
	sk, ok := r.(io.Seeker)
	if !ok {
		return -1, nil
	}
	start, err := sk.Seek(0, io.SeekCurrent)
	if err != nil {
		return -1, nil
	}
	var h [12]byte
	if _, err := io.ReadFull(r, h[:]); err != nil || string(h[:4]) != "RIFF" || string(h[8:]) != "WEBP" {
		return 0, ErrMalformed
	}
	end := int64(binary.LittleEndian.Uint32(h[4:])) + 8
	pos, removed := int64(12), int64(0)
	for pos < end {
		var ch [8]byte
		if _, err := io.ReadFull(r, ch[:]); err != nil {
			return 0, ErrMalformed
		}
		n := int64(binary.LittleEndian.Uint32(ch[4:]))
		n += n & 1
		if pos+8+n > end {
			return 0, ErrMalformed
		}
		if webpRemovable(string(ch[:4])) {
			removed += 8 + n
		}
		pos += 8 + n
		if _, err := sk.Seek(n, io.SeekCurrent); err != nil {
			return 0, err
		}
	}
	if _, err := sk.Seek(start, io.SeekStart); err != nil {
		return 0, err
	}
	return removed, nil
}

// filterWebP removes EXIF and XMP chunks and clears the matching VP8X flags. removed is the total
// size to be removed (from prescan) or -1; in the latter case the RIFF size cannot be rewritten
// up front, so each removed chunk becomes a zero-filled JUNK chunk of the same size.
func filterWebP(s *src, pub io.Writer, m *metaW, info *Info, removed int64) error {
	h, err := s.full(12)
	if err != nil || string(h[:4]) != "RIFF" || string(h[8:]) != "WEBP" {
		return ErrMalformed
	}
	size := int64(binary.LittleEndian.Uint32(h[4:]))
	end := size + 8
	if end < 12 {
		return ErrMalformed
	}
	if removed > 0 {
		var nb [4]byte
		binary.LittleEndian.PutUint32(nb[:], uint32(size-removed))
		if err := m.recBytes(4, h[4:8], 4); err != nil {
			return err
		}
		copy(h[4:8], nb[:])
	}
	pub.Write(h)
	for s.pos < end {
		start := s.pos
		ch, err := s.full(8)
		if err != nil {
			return err
		}
		typ := string(ch[:4])
		n := int64(binary.LittleEndian.Uint32(ch[4:]))
		padded := n + n&1
		if start+8+padded > end {
			return ErrMalformed
		}
		switch {
		case typ == "VP8X" && n >= 10:
			body, err := s.full(int(padded))
			if err != nil {
				return err
			}
			orig := body[0]
			body[0] &^= vp8xExif | vp8xXMP
			pub.Write(ch)
			pub.Write(body)
			if orig != body[0] {
				// Record the one flag byte; it sits after the 8 byte chunk header.
				if err := m.recBytes(start+8, []byte{orig}, 1); err != nil {
					return err
				}
			}
		case webpRemovable(typ):
			pubLen := int64(0)
			if removed < 0 {
				pubLen = 8 + padded
				pub.Write([]byte("JUNK"))
				pub.Write(ch[4:])
				zero := make([]byte, 4096)
				for left := padded; left > 0; {
					k := min(left, int64(len(zero)))
					pub.Write(zero[:k])
					left -= k
				}
			}
			if err := m.rec(start, 8+padded, pubLen); err != nil {
				return err
			}
			m.w.Write(ch)
			var c capture
			if err := s.copyN(io.MultiWriter(m.w, &c), padded); err != nil {
				return err
			}
			if cb := c.bytes(); len(cb) >= int(n) {
				if typ == "EXIF" {
					info.setEXIF(cb[:n])
				} else {
					info.setXMP(cb[:n])
				}
			}
		default:
			pub.Write(ch)
			if err := s.copyN(pub, padded); err != nil {
				return err
			}
		}
	}
	return s.rest(pub, nil)
}
