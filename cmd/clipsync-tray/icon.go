package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/png"
)

const iconSize = 44 // 22pt at 2x

// icon draws two offset sheets of paper, the front one with lines on it.
func icon(ink color.NRGBA) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, iconSize, iconSize))
	fill := func(r image.Rectangle, c color.Color) {
		draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
	}
	sheet := func(at image.Point, c color.Color) {
		r := image.Rect(0, 0, 24, 32).Add(at)
		fill(r, c)
		fill(r.Inset(3), color.Transparent)
	}
	faded := ink
	faded.A /= 2
	sheet(image.Pt(14, 8), faded)
	sheet(image.Pt(8, 4), ink)
	for y := 14; y <= 26; y += 6 {
		fill(image.Rect(13, y, 27, y+3), ink)
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img) // a Buffer can't fail
	return buf.Bytes()
}

// ico wraps a PNG in the icon format that Windows wants.
func ico(png []byte) []byte {
	const header = 6 + 16
	b := []byte{0, 0, 1, 0, 1, 0} // an icon file with one image
	b = append(b, iconSize, iconSize, 0, 0, 1, 0, 32, 0)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(png)))
	b = binary.LittleEndian.AppendUint32(b, header)
	return append(b, png...)
}
