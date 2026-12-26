package design

import (
	"bytes"
	"compress/zlib"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestEditablePage(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	d := New()
	s := image.NewRGBA(image.Rect(0, 0, 3, 3))
	s.Set(1, 1, color.RGBA{255, 22, 44, 255})
	asset, e := PNG(s)
	if e != nil {
		t.Fatal(e)
	}
	if e = d.Import(asset); e != nil {
		t.Fatal(e)
	}
	if e = d.SaveVersion(); e != nil {
		t.Fatal(e)
	}
	d.Add(Layer{Kind: "rect", X: 1, Y: 1, W: 250, H: 120, Color: 0x00aa11})
	d.Undo()
	if len(d.Layers) != 1 {
		t.Fatal("undo")
	}
	d.Redo()
	d.Add(Layer{Kind: "text", Text: "Alma 设计", W: 200, H: 40, Color: 0x112233})
	data, e := d.Source()
	if e != nil {
		t.Fatal(e)
	}
	opened, e := Open(data)
	if e != nil {
		t.Fatal(e)
	}
	if opened.Layers[2].Text != "Alma 设计" {
		t.Fatal("editable text missing")
	}
	opened.Restore(0)
	if len(opened.Layers) != 1 || opened.Render().RGBAAt(479, 299).R != 255 || opened.Render().RGBAAt(479, 299).G != 22 {
		t.Fatal("version lost asset")
	}
	opened.Undo()
	surface := opened.Render()
	raw, e := PNG(surface)
	if e != nil {
		t.Fatal(e)
	}
	p, e := png.Decode(bytes.NewReader(raw))
	if e != nil || p.At(55, 90) != (color.RGBA{0, 170, 17, 255}) {
		t.Fatal("png", e)
	}
	pdf := PDF(surface)
	_, body, ok := bytes.Cut(pdf, []byte("stream\n"))
	if !ok {
		t.Fatal("no pdf image")
	}
	zr, e := zlib.NewReader(bytes.NewReader(body))
	if e != nil {
		t.Fatal(e)
	}
	rgb, e := io.ReadAll(zr)
	zr.Close()
	idx := 3 * (90*Width + 55)
	if e != nil || len(rgb) != Width*Height*3 || !bytes.Equal(rgb[idx:idx+3], []byte{0, 170, 17}) {
		t.Fatal("PDF disagrees with canvas")
	}
	dir := filepath.Join(t.TempDir(), "sample.vetd")
	if e = Bundle(dir, data, raw); e != nil {
		t.Fatal(e)
	}
	manifest := filepath.Join(dir, "design.json")
	copyDoc, e := OpenPath(manifest)
	if e != nil {
		t.Fatal(e)
	}
	again, e := copyDoc.Source()
	if e != nil || !bytes.Equal(data, again) {
		t.Fatal("bundle roundtrip changed source")
	}
	if e = Bundle(dir, data, raw); e == nil {
		t.Fatal("overwrote existing bundle")
	}
	if e = os.WriteFile(filepath.Join(dir, "frames", "alma.tsx"), []byte("external source"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = OpenPath(manifest); e == nil {
		t.Fatal("accepted modified TSX")
	}
}
func TestDesignRejectsActiveAndOversizeContent(t *testing.T) {
	d := New()
	for _, src := range []string{"<svg onload='run()'/>", "https://invalid.example/preview.png"} {
		if d.Import([]byte(src)) == nil {
			t.Fatal("accepted active input")
		}
	}
	for _, src := range []string{`{"Format":"alma-design-v1","Assets":{},"Script":"run"}`, `{"Format":"alma-design-v1","Assets":{},"Layers":[{"Kind":"image","Asset":"../private","W":10,"H":10}]}`, `{"Format":"alma-design-v1","Assets":{},"Layers":[{"Kind":"rect","W":100000,"H":10}]}`} {
		if _, e := Open([]byte(src)); e == nil {
			t.Fatal(src)
		}
	}
}
