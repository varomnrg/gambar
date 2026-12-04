// Package config reads gambar's settings from GAMBAR_* environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/varomnrg/gambar/internal/code"
)

// Config is the whole runtime configuration.
type Config struct {
	DataDir        string
	PrivateAddr    string
	PublicAddr     string
	PrivateBaseURL string
	PublicBaseURL  string
	OperatorToken  string
	ClientIPHeader string
	MaxImageBytes  int64
	CodeLetters    int
	OCR            string
	OCRLangs       string
}

// Load reads the environment through getenv (os.Getenv in production).
func Load(getenv func(string) string) (Config, error) {
	get := func(k, def string) string {
		if v := getenv("GAMBAR_" + k); v != "" {
			return v
		}
		return def
	}
	c := Config{
		DataDir:        get("DATA_DIR", "./data"),
		PrivateAddr:    get("PRIVATE_ADDR", "127.0.0.1:8080"),
		PublicAddr:     getenv("GAMBAR_PUBLIC_ADDR"),
		PrivateBaseURL: strings.TrimRight(get("PRIVATE_BASE_URL", "http://localhost:8080"), "/"),
		PublicBaseURL:  strings.TrimRight(getenv("GAMBAR_PUBLIC_BASE_URL"), "/"),
		ClientIPHeader: getenv("GAMBAR_PUBLIC_CLIENT_IP_HEADER"),
		OCR:            get("OCR", "tesseract"),
		OCRLangs:       get("OCR_LANGS", "eng+ind"),
	}
	if c.OCR == "off" {
		c.OCR = "" // OCR disabled
	}
	var err error
	if c.MaxImageBytes, err = intVar(get("MAX_IMAGE_BYTES", "15728640")); err != nil || c.MaxImageBytes < 1 {
		return c, errors.New("GAMBAR_MAX_IMAGE_BYTES must be a positive number")
	}
	n, err := intVar(get("CODE_LETTERS", "6"))
	if err != nil || n < code.MinLetters || n > 32 {
		return c, fmt.Errorf("GAMBAR_CODE_LETTERS must be between %d and 32", code.MinLetters)
	}
	c.CodeLetters = int(n)
	if c.PublicAddr != "" && c.PublicBaseURL == "" {
		return c, errors.New("GAMBAR_PUBLIC_BASE_URL is required when GAMBAR_PUBLIC_ADDR is set")
	}
	if c.PublicBaseURL == "" {
		c.PublicBaseURL = c.PrivateBaseURL
	}
	tok := getenv("GAMBAR_OPERATOR_TOKEN")
	if f := getenv("GAMBAR_OPERATOR_TOKEN_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return c, errors.New("GAMBAR_OPERATOR_TOKEN_FILE is not readable")
		}
		tok = strings.TrimSpace(string(b))
	}
	if tok != "" && len(tok) < 32 {
		return c, errors.New("the operator token must be at least 32 characters")
	}
	c.OperatorToken = tok
	return c, nil
}

func intVar(s string) (int64, error) { return strconv.ParseInt(strings.TrimSpace(s), 10, 64) }
