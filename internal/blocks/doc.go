// Package blocks separates an image file's metadata blocks (EXIF, XMP, IPTC, text chunks) from the
// rest of the file while streaming, and can put them back so the original bytes are rebuilt exactly.
package blocks
