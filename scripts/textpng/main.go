// Command textpng writes a PNG of the words "connection refused" to stdout, for the OCR smoke test.
package main

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

func main() {
	f, err := opentype.Parse(goregular.TTF)
	if err != nil {
		os.Exit(1)
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 48, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		os.Exit(1)
	}
	im := image.NewGray(image.Rect(0, 0, 900, 120))
	draw.Draw(im, im.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	d := font.Drawer{Dst: im, Src: image.NewUniform(color.Black), Face: face, Dot: fixed.P(30, 75)}
	d.DrawString("connection refused")
	if err := png.Encode(os.Stdout, im); err != nil {
		os.Exit(1)
	}
}
