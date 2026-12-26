// Package design edits a bounded, data-only page. Documents contain no paths,
// scripts, URLs to resolve, or handles to desktop or collaboration services.
package design

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"io"
	"slices"
	"strings"
)

const (
	Width     = 960
	Height    = 600
	MaxAsset  = 6 << 20
	MaxSource = 32 << 20
	MaxLayers = 64
	maxPixels = 16 << 20
)

var (
	ErrSource = errors.New("源稿格式无效或超出限制，仅支持 Alma Design v1。")
	ErrImage  = errors.New("请选择 PNG 或 JPEG（每张 ≤ 6 MiB，素材合计 ≤ 1600 万像素）。")
)

type Layer struct {
	Kind       string
	X, Y, W, H int
	Color      uint32
	Text       string `json:",omitempty"`
	Asset      string `json:",omitempty"`
}
type Page []Layer
type Document struct {
	Format     string
	Layers     Page
	Versions   []Page
	Assets     map[string][]byte
	images     map[string]image.Image
	undo, redo []Page
}

func New() *Document {
	return &Document{Format: "alma-design-v1", Assets: map[string][]byte{}, images: map[string]image.Image{}}
}
func (d *Document) SaveVersion() error {
	if len(d.Versions) >= 64 {
		return errors.New("源稿已有 64 个版本，请另存当前页面。")
	}
	d.Versions = append(d.Versions, slices.Clone(d.Layers))
	return nil
}
func (d *Document) Restore(index int) { d.Begin(); d.Layers = slices.Clone(d.Versions[index]) }
func (d *Document) Begin() {
	if len(d.undo) == 64 {
		d.undo = d.undo[1:]
	}
	d.undo = append(d.undo, slices.Clone(d.Layers))
	d.redo = nil
}
func (d *Document) Undo() {
	if n := len(d.undo); n > 0 {
		d.redo = append(d.redo, d.Layers)
		d.Layers = d.undo[n-1]
		d.undo = d.undo[:n-1]
	}
}
func (d *Document) Redo() {
	if n := len(d.redo); n > 0 {
		d.undo = append(d.undo, d.Layers)
		d.Layers = d.redo[n-1]
		d.redo = d.redo[:n-1]
	}
}
func (d *Document) Add(l Layer) error {
	if len(d.Layers) >= MaxLayers {
		return errors.New("单页最多 64 个图层。")
	}
	d.Begin()
	d.Layers = append(d.Layers, l)
	return nil
}
func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func (d *Document) decode(data []byte) (image.Image, error) {
	if len(data) > MaxAsset {
		return nil, ErrImage
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || kind != "png" && kind != "jpeg" || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 8192 || cfg.Height > 8192 {
		return nil, ErrImage
	}
	pixels := cfg.Width * cfg.Height
	for _, img := range d.images {
		pixels += img.Bounds().Dx() * img.Bounds().Dy()
	}
	if pixels > maxPixels {
		return nil, ErrImage
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrImage
	}
	return img, nil
}
func (d *Document) Import(data []byte) error {
	id := digest(data)
	img := d.images[id]
	if img == nil {
		total := len(data)
		for _, b := range d.Assets {
			total += len(b)
		}
		if total > 16<<20 || len(d.Assets) >= 64 {
			return ErrImage
		}
		var err error
		img, err = d.decode(data)
		if err != nil {
			return err
		}
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	scale := min(1., 720./float64(w), 480./float64(h))
	w = max(1, int(float64(w)*scale))
	h = max(1, int(float64(h)*scale))
	if err := d.Add(Layer{Kind: "image", Asset: id, X: (Width - w) / 2, Y: (Height - h) / 2, W: w, H: h}); err != nil {
		return err
	}
	d.Assets[id], d.images[id] = data, img
	return nil
}
func (l *Layer) Fit() {
	l.W = max(1, min(l.W, Width))
	l.H = max(1, min(l.H, Height))
	if l.Kind == "text" {
		l.H = min(144, max(10, l.H))
	}
	l.X = min(Width-l.W, max(0, l.X))
	l.Y = min(Height-l.H, max(0, l.Y))
}
func (d *Document) validate() error {
	if d.Format != "alma-design-v1" || len(d.Versions) > 64 || len(d.Assets) > 64 {
		return ErrSource
	}
	for _, page := range append(slices.Clone(d.Versions), d.Layers) {
		if len(page) > MaxLayers {
			return ErrSource
		}
		for _, l := range page {
			fit := l
			fit.Fit()
			if fit != l || l.Color > 0xffffff || len(l.Text) > 2048 || strings.ContainsAny(l.Text, "\r\n\x00") {
				return ErrSource
			}
			switch l.Kind {
			case "image":
				if d.images[l.Asset] == nil {
					return ErrSource
				}
			case "text", "rect":
			default:
				return ErrSource
			}
		}
	}
	return nil
}
func (d *Document) Source() ([]byte, error) {
	if err := d.validate(); err != nil {
		return nil, err
	}
	// Do not include deleted images that exist only in the undo stack.
	out := *d
	out.Assets = map[string][]byte{}
	for _, page := range append(slices.Clone(d.Versions), d.Layers) {
		for _, l := range page {
			if l.Kind == "image" {
				out.Assets[l.Asset] = d.Assets[l.Asset]
			}
		}
	}
	b, err := json.Marshal(&out)
	if err != nil || len(b) > MaxSource {
		return nil, ErrSource
	}
	return b, nil
}
func Open(data []byte) (*Document, error) {
	if len(data) > MaxSource {
		return nil, ErrSource
	}
	d := &Document{images: map[string]image.Image{}}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(d) != nil || dec.Decode(new(any)) != io.EOF || d.Assets == nil || len(d.Assets) > 64 {
		return nil, ErrSource
	}
	for id, b := range d.Assets {
		if id != digest(b) {
			return nil, ErrSource
		}
		img, err := d.decode(b)
		if err != nil {
			return nil, err
		}
		d.images[id] = img
	}
	if err := d.validate(); err != nil {
		return nil, err
	}
	return d, nil
}
