package blocks

import (
	"bytes"
	"io"
)

// readSubs reads GIF sub-blocks up to and including the 0 terminator, returning them verbatim
// (length bytes included).
func readSubs(s *src) ([]byte, error) {
	var out []byte
	for {
		n, err := s.readByte()
		if err != nil {
			return nil, err
		}
		out = append(out, n)
		if n == 0 {
			return out, nil
		}
		b, err := s.full(int(n))
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
}

// copySubs streams sub-blocks through to pub.
func copySubs(s *src, pub io.Writer) error {
	for {
		n, err := s.readByte()
		if err != nil {
			return err
		}
		pub.Write([]byte{n})
		if n == 0 {
			return nil
		}
		if err := s.copyN(pub, int64(n)); err != nil {
			return err
		}
	}
}

// filterGIF drops comment extensions and application extensions other than NETSCAPE2.0 and
// ANIMEXTS1.0. A removed extension is buffered (it is one block) before it is written to meta.
func filterGIF(s *src, pub io.Writer, m *metaW, info *Info) error {
	hdr, err := s.full(13)
	if err != nil || (string(hdr[:6]) != "GIF87a" && string(hdr[:6]) != "GIF89a") {
		return ErrMalformed
	}
	pub.Write(hdr)
	if hdr[10]&0x80 != 0 {
		if err := s.copyN(pub, 3<<(hdr[10]&7+1)); err != nil {
			return err
		}
	}
	for {
		start := s.pos
		c, err := s.readByte()
		if err != nil {
			return err
		}
		switch c {
		case 0x3B:
			pub.Write([]byte{c})
			return s.rest(pub, nil)
		case 0x21:
			label, err := s.readByte()
			if err != nil {
				return err
			}
			if label == 0xFE {
				subs, err := readSubs(s)
				if err != nil {
					return err
				}
				if err := m.recBytes(start, append([]byte{0x21, label}, subs...), 0); err != nil {
					return err
				}
				continue
			}
			if label == 0xFF {
				n, err := s.readByte()
				if err != nil {
					return err
				}
				id, err := s.full(int(n))
				if err != nil {
					return err
				}
				if n == 11 && (string(id) == "NETSCAPE2.0" || string(id) == "ANIMEXTS1.0") {
					pub.Write(append([]byte{0x21, label, n}, id...))
					if err := copySubs(s, pub); err != nil {
						return err
					}
					continue
				}
				subs, err := readSubs(s)
				if err != nil {
					return err
				}
				orig := append(append([]byte{0x21, label, n}, id...), subs...)
				if string(id) == "XMP DataXMP" {
					// The packet is stored raw in place of sub-block lengths and ends with a
					// 258 byte "magic trailer" that starts 0x01 0xFF 0xFE.
					p := subs[:len(subs)-1]
					if i := bytes.Index(p, []byte{0x01, 0xFF, 0xFE}); i >= 0 {
						p = p[:i]
					}
					info.setXMP(p)
				}
				if err := m.recBytes(start, orig, 0); err != nil {
					return err
				}
				continue
			}
			// other extension (graphic control, plain text): keep
			pub.Write([]byte{c, label})
			if err := copySubs(s, pub); err != nil {
				return err
			}
		case 0x2C:
			d, err := s.full(9)
			if err != nil {
				return err
			}
			pub.Write([]byte{c})
			pub.Write(d)
			if d[8]&0x80 != 0 {
				if err := s.copyN(pub, 3<<(d[8]&7+1)); err != nil {
					return err
				}
			}
			if err := s.copyN(pub, 1); err != nil { // LZW minimum code size
				return err
			}
			if err := copySubs(s, pub); err != nil {
				return err
			}
		default:
			return ErrMalformed
		}
	}
}
