package blocks

import (
	"bytes"
	"encoding/binary"
	"io"
)

var (
	jpegExif   = []byte("Exif\x00\x00")
	jpegXMP    = []byte("http://ns.adobe.com/xap/1.0/\x00")
	jpegXMPExt = []byte("http://ns.adobe.com/xmp/extension/\x00")
)

// orientationBlock is a minimal APP1 segment holding only the Orientation tag (big endian TIFF).
func orientationBlock(o int) []byte {
	b := []byte{0xFF, 0xE1, 0, 0}
	b = append(b, jpegExif...)
	b = append(b, 'M', 'M', 0, 42, 0, 0, 0, 8)  // header, IFD0 at 8
	b = append(b, 0, 1)                         // one entry
	b = append(b, 0x01, 0x12, 0, 3, 0, 0, 0, 1) // Orientation, SHORT, count 1
	b = append(b, 0, byte(o), 0, 0)             // value
	b = append(b, 0, 0, 0, 0)                   // no next IFD
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)-2))
	return b
}

// filterJPEG removes APP1 (Exif, XMP, extended XMP), APP13 and COM segments. If the first Exif
// segment had Orientation 2..8 it is replaced in place by an orientation-only Exif segment.
// Everything from SOS on is copied verbatim and must end with EOI. The replacement takes the
// place of the removed segment, which keeps meta records in file order.
// pub is a bufio.Writer, whose write errors are sticky and surface at Flush.
func filterJPEG(s *src, pub io.Writer, m *metaW, info *Info) error {
	soi, err := s.full(2)
	if err != nil || soi[0] != 0xFF || soi[1] != 0xD8 {
		return ErrMalformed
	}
	pub.Write(soi)
	replaced := false
	for {
		// Find the next marker: 0xFF, optional 0xFF fill, then the code.
		b, err := s.readByte()
		if err != nil {
			return err
		}
		if b != 0xFF {
			return ErrMalformed
		}
		start := s.pos - 1
		code, err := s.readByte()
		if err != nil {
			return err
		}
		for code == 0xFF {
			pub.Write([]byte{0xFF})
			start = s.pos - 1
			if code, err = s.readByte(); err != nil {
				return err
			}
		}
		if code == 0xD9 { // EOI: trailing bytes (if any) pass through
			pub.Write([]byte{0xFF, code})
			return s.rest(pub, nil)
		}
		if code == 0x01 || code == 0xD8 || (code >= 0xD0 && code <= 0xD7) {
			pub.Write([]byte{0xFF, code})
			continue
		}
		lb, err := s.full(2)
		if err != nil {
			return err
		}
		l := int(binary.BigEndian.Uint16(lb))
		if l < 2 {
			return ErrMalformed
		}
		head := []byte{0xFF, code, lb[0], lb[1]}
		if code == 0xDA { // SOS: header, then entropy data and the rest verbatim
			pub.Write(head)
			if err := s.copyN(pub, int64(l-2)); err != nil {
				return err
			}
			var tail [2]byte
			if err := s.rest(pub, &tail); err != nil {
				return err
			}
			if tail != [2]byte{0xFF, 0xD9} {
				return ErrMalformed
			}
			return nil
		}
		if code != 0xE1 && code != 0xED && code != 0xFE { // not a candidate: copy through
			pub.Write(head)
			if err := s.copyN(pub, int64(l-2)); err != nil {
				return err
			}
			continue
		}
		payload, err := s.full(l - 2)
		if err != nil {
			return err
		}
		seg := append(head, payload...)
		isExif := code == 0xE1 && bytes.HasPrefix(payload, jpegExif)
		isXMP := code == 0xE1 && bytes.HasPrefix(payload, jpegXMP)
		isExt := code == 0xE1 && bytes.HasPrefix(payload, jpegXMPExt)
		if code == 0xE1 && !isExif && !isXMP && !isExt {
			pub.Write(seg) // some other APP1: keep
			continue
		}
		if isExif {
			first := info.EXIF == nil
			info.setEXIF(payload)
			if first && !replaced && info.Orientation >= 2 {
				ob := orientationBlock(info.Orientation)
				replaced = true
				pub.Write(ob)
				if err := m.recBytes(start, seg, int64(len(ob))); err != nil {
					return err
				}
				continue
			}
		}
		if isXMP {
			info.setXMP(payload[len(jpegXMP):])
		}
		if err := m.recBytes(start, seg, 0); err != nil {
			return err
		}
	}
}
