package config

import "testing"

func TestLoad(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	c, err := Load(env(nil))
	if err != nil || c.CodeLetters != 6 || c.MaxImageBytes != 15<<20 || c.OCR != "tesseract" || c.OCRLangs != "eng+ind" || c.PublicBaseURL != c.PrivateBaseURL {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	for name, m := range map[string]map[string]string{
		"letters below 6":         {"GAMBAR_CODE_LETTERS": "5"},
		"short operator token":    {"GAMBAR_OPERATOR_TOKEN": "short"},
		"public without base url": {"GAMBAR_PUBLIC_ADDR": ":8081"},
	} {
		if _, err := Load(env(m)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err = Load(env(map[string]string{"GAMBAR_OCR": "", "GAMBAR_CODE_LETTERS": "8"}))
	if err != nil || c.CodeLetters != 8 {
		t.Fatalf("%+v %v", c, err)
	}
}
