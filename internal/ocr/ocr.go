// Package ocr reads the text in an image with the tesseract program, run as a separate process so
// gambar stays a pure-Go build and a crash or hang in OCR cannot take the server down.
package ocr

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

// Timeout bounds one image.
const Timeout = 60 * time.Second

// MaxText caps the stored text.
const MaxText = 64 << 10

// Reader runs tesseract.
type Reader struct {
	Program string        // path or name of tesseract; "" disables OCR
	Langs   string        // e.g. "eng+ind"
	Timeout time.Duration // per image; 0 means the package Timeout
}

// ErrDisabled means no OCR program is configured.
var ErrDisabled = errors.New("ocr disabled")

// Read returns the text found in the image file at path, whitespace-normalised.
func (r Reader) Read(ctx context.Context, path string) (string, error) {
	if r.Program == "" {
		return "", ErrDisabled
	}
	limit := r.Timeout
	if limit <= 0 {
		limit = Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	langs := r.Langs
	if langs == "" {
		langs = "eng"
	}
	cmd := exec.CommandContext(ctx, r.Program, path, "-", "-l", langs, "--psm", "3")
	var out bytes.Buffer
	cmd.Stdout = &capped{b: &out, max: MaxText * 2}
	cmd.Stderr = nil
	cmd.Env = []string{"OMP_THREAD_LIMIT=1"} // one core per image
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}
	return Normalize(out.String()), nil
}

// Normalize collapses whitespace, drops control characters and caps the length.
func Normalize(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > MaxText {
		s = s[:MaxText]
		for !utf8Valid(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

func utf8Valid(s string) bool { return strings.ToValidUTF8(s, "\uFFFD") == s }

type capped struct {
	b   *bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.b.Len(); room > 0 {
		if len(p) > room {
			c.b.Write(p[:room])
		} else {
			c.b.Write(p)
		}
	}
	return len(p), nil
}
