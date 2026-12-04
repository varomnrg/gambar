package blocks

import (
	"bytes"
	"encoding/binary"
	"io"
)

var pngSig = []byte("\x89PNG\r\n\x1a\n")

// filterPNG drops eXIf, tEXt, iTXt, zTXt and tIME chunks. Kept chunks (and their CRCs) are untouched.
func filterPNG(s *src, pub io.Writer, m *metaW, info *Info) error {
	sig, err := s.full(8)
	if err != nil || !bytes.Equal(sig, pngSig) {
		return ErrMalformed
	}
	pub.Write(sig)
	for {
		start := s.pos
		h, err := s.full(8)
		if err != nil {
			return err
		}
		n := int64(binary.BigEndian.Uint32(h))
		typ := string(h[4:])
		if n > 1<<31-1 {
			return ErrMalformed
		}
		switch typ {
		case "eXIf", "tEXt", "iTXt", "zTXt", "tIME":
			if err := m.rec(start, n+12, 0); err != nil {
				return err
			}
			m.w.Write(h)
			var c capture
			if err := s.copyN(io.MultiWriter(m.w, &c), n); err != nil {
				return err
			}
			if err := s.copyN(m.w, 4); err != nil { // CRC
				return err
			}
			switch {
			case typ == "eXIf":
				info.setEXIF(c.bytes())
			case typ == "iTXt" && bytes.HasPrefix(c.bytes(), []byte("XML:com.adobe.xmp\x00")):
				// keyword, NUL, compression flag, method, language NUL, translated NUL, text
				b := c.bytes()[len("XML:com.adobe.xmp\x00"):]
				if len(b) >= 2 && b[0] == 0 {
					b = b[2:]
					for k := 0; k < 2; k++ {
						i := bytes.IndexByte(b, 0)
						if i < 0 {
							b = nil
							break
						}
						b = b[i+1:]
					}
					info.setXMP(b)
				}
			}
		default:
			pub.Write(h)
			if err := s.copyN(pub, n+4); err != nil {
				return err
			}
			if typ == "IEND" {
				return s.rest(pub, nil)
			}
		}
	}
}
