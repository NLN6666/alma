package design

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// Only host fonts, never paths or font programs supplied by a document.
var typeface = sync.OnceValue(func() *opentype.Font {
	if runtime.GOOS == "windows" {
		if b, e := os.ReadFile(filepath.Join(os.Getenv("WINDIR"), "Fonts", "msyh.ttc")); e == nil {
			if c, e := opentype.ParseCollection(b); e == nil {
				if f, e := c.Font(0); e == nil {
					return f
				}
			}
		}
	}
	f, _ := opentype.Parse(goregular.TTF)
	return f
})

func (d *Document) Render() *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, Width, Height))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	for _, l := range d.Layers {
		r := image.Rect(l.X, l.Y, l.X+l.W, l.Y+l.H)
		ink := image.NewUniform(color.RGBA{uint8(l.Color >> 16), uint8(l.Color >> 8), uint8(l.Color), 255})
		switch l.Kind {
		case "rect":
			draw.Draw(dst, r, ink, image.Point{}, draw.Src)
		case "image":
			src := d.images[l.Asset]
			xdraw.BiLinear.Scale(dst, r, src, src.Bounds(), draw.Over, nil)
		case "text":
			face, err := opentype.NewFace(typeface(), &opentype.FaceOptions{Size: float64(l.H) * .72, DPI: 72, Hinting: font.HintingFull})
			if err != nil {
				continue
			}
			dr := font.Drawer{Dst: dst.SubImage(r).(*image.RGBA), Src: ink, Face: face, Dot: fixed.P(l.X, l.Y+face.Metrics().Ascent.Ceil())}
			dr.DrawString(l.Text)
			face.Close()
		}
	}
	return dst
}
func PNG(img *image.RGBA) ([]byte, error) {
	var b bytes.Buffer
	err := png.Encode(&b, img)
	return b.Bytes(), err
}

// A single opaque RGB page: PDF and PNG use the exact preview pixels.
func PDF(img *image.RGBA) []byte {
	var data, out bytes.Buffer
	z := zlib.NewWriter(&data)
	row := make([]byte, Width*3)
	for y := range Height {
		for x := range Width {
			i := img.PixOffset(x, y)
			copy(row[x*3:], img.Pix[i:i+3])
		}
		z.Write(row)
	}
	z.Close()
	out.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	var offsets []int
	object := func(body string) {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	object("<< /Type /Catalog /Pages 2 0 R >>")
	object("<< /Type /Pages /Count 1 /Kids [3 0 R] >>")
	object(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Resources << /XObject << /PageImage 4 0 R >> >> /Contents 5 0 R >>", Width, Height))
	object(fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", Width, Height, data.Len(), data.Bytes()))
	commands := fmt.Sprintf("q %d 0 0 %d 0 0 cm /PageImage Do Q", Width, Height)
	object(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(commands), commands))
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, pos := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", pos)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return out.Bytes()
}
