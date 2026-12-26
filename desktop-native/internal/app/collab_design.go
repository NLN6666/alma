package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/design"
)

func designEnabled() bool { return os.Getenv("ALMA_DISABLE_DESIGN") != "1" }

type designDraft struct {
	doc   *design.Document
	dirty bool
}
type designRoom struct {
	*designDraft
	selected             int
	dragging             bool
	dx, dy               float32
	input, mode, confirm string
	pixels               *image.RGBA
	bitmap               *ui.Bitmap
	assets               []designAsset
	preview              designExport
	receipt              designReceipt
	pending              designRequest
}

func (r *designRoom) change(index int) {
	r.dirty = true
	r.pixels = nil
	r.bitmap = nil
	r.confirm = ""
	r.preview = designExport{}
	r.selectLayer(index)
}
func (r *designRoom) selectLayer(index int) {
	r.selected = index
	r.input = ""
	if index >= 0 && index < len(r.doc.Layers) {
		r.input = r.doc.Layers[index].Text
	}
}
func (r *designRoom) image() *image.RGBA {
	if r.pixels == nil {
		r.pixels = r.doc.Render()
	}
	return r.pixels
}
func (r *designRoom) export(ext string) (designExport, error) {
	x := designExport{Name: fmt.Sprintf("design-v%d.%s", len(r.doc.Versions)+1, ext), Destination: "submission"}
	var e error
	switch ext {
	case "png":
		x.Data, e = design.PNG(r.image())
	case "pdf":
		x.Data = design.PDF(r.image())
	case "json", "vetd":
		x.Data, e = r.doc.Source()
	default:
		e = design.ErrSource
	}
	if ext == "png" || ext == "pdf" {
		x.fingerprint = x.digest()
	}
	return x, e
}
func (a *App) designRequest(f *linkFlow, op string, asset designAsset) {
	s, r := &a.collab, f.design
	if f.busy || !a.linkActive(f) || s.pending.ID != "" {
		return
	}
	r.pending = designRequest{op: op, path: designReceiptPath(f.key, f.target), identity: f.target, asset: asset, export: r.preview, prior: r.receipt}
	f.busy, f.action, f.notice = true, "design", ""
	payload, _ := json.Marshal(map[string]any{"user": f.target.User, "epoch": s.links.selection.Epoch, "project": f.target.Project, "task": f.target.Task})
	s.send("resolve", string(payload))
}
func (a *App) designResolved(f *linkFlow, i linkIdentity) {
	s, r := &a.collab, f.design
	q := r.pending
	r.pending = designRequest{}
	if !designEnabled() {
		s.dropFlow()
		return
	}
	if q.op == "open" {
		f.target = i
		key := linkDigest(f.key, i.Project, i.Task)
		if s.designDrafts == nil {
			s.designDrafts = make(map[string]*designDraft)
		}
		if s.designDrafts[key] == nil {
			s.designDrafts[key] = &designDraft{doc: design.New()}
		}
		r.designDraft = s.designDrafts[key]
		r.selectLayer(len(r.doc.Layers) - 1)
		rec, e := loadDesignReceipt(q.path)
		if e != nil {
			f.notice = e.Error()
		} else if rec.UploadID != "" {
			r.receipt = rec
			f.notice = "上一次交付尚未核实。请先核实发布状态。"
		}
		return
	}
	if i != f.target {
		s.dropFlow()
		s.status = errDesignVersion.Error()
		return
	}
	panel := s.panel
	ctx, cancel := context.WithTimeout(a.ctx, 45*time.Second)
	f.cancel = cancel
	f.busy = true
	go func() {
		defer cancel()
		call, e := designAgent(panel, i)
		var reply designReply
		if e == nil {
			reply, e = q.execute(ctx, call)
		}
		a.update(func() {
			if !a.linkActive(f) || f.design != r {
				return
			}
			f.busy = false
			if q.op != "download" && q.op != "assets" && (e == nil || reply.receipt.UploadID != "") {
				r.receipt = reply.receipt
			}
			if e != nil {
				f.notice = e.Error()
				return
			}
			f.notice = reply.notice
			switch q.op {
			case "assets":
				r.assets = reply.assets
				r.mode = "assets"
			case "download":
				if e := r.doc.Import(reply.data); e != nil {
					f.notice = e.Error()
					return
				}
				r.change(len(r.doc.Layers) - 1)
				r.mode = ""
			default:
				if r.receipt.UploadID == "" {
					r.preview = designExport{}
					r.mode = ""
				}
			}
		})
	}()
}

// The OS picker is the only path authority. File bytes never pass through
// the WebView. Recheck the active flow after the modal dialog returns.
func (a *App) designDialog(f *linkFlow, kind string) {
	r := f.design
	win := a.win
	opening := kind == "open" || kind == "image"
	var x designExport
	var preview []byte
	var e error
	if !opening {
		x, e = r.export(kind)
		if kind == "vetd" && e == nil {
			preview, e = design.PNG(r.image())
		}
		if e != nil {
			f.notice = e.Error()
			return
		}
	}
	f.busy = true
	f.notice = ""
	go func() {
		var path string
		if opening {
			exts := []string{"png", "jpg", "jpeg"}
			if kind == "open" {
				exts = []string{"json"}
			}
			var paths []string
			paths, e = mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: win, Filters: []mygo.FileFilter{{Name: "Design", Extensions: exts}}})
			if len(paths) > 0 {
				path = paths[0]
			}
		} else {
			path, e = k1DlAsk(a, x.Name)
		}
		a.update(func() {
			if !a.linkActive(f) || f.design != r {
				return
			}
			if e != nil || path == "" {
				f.busy = false
				if e != nil {
					f.notice = "文件选择失败，请重试。"
				}
				return
			}
			if !opening && filepath.Ext(path) == "" {
				path += "." + kind
			}
			ctx, cancel := context.WithCancel(a.ctx)
			f.cancel = cancel
			go func() {
				defer cancel()
				var doc *design.Document
				var data []byte
				var err error
				if ctx.Err() != nil {
					return
				}
				switch kind {
				case "image":
					data, err = design.Read(path, design.MaxAsset)
				case "open":
					doc, err = design.OpenPath(path)
				case "vetd":
					err = design.Bundle(path, x.Data, preview)
				default:
					err = design.Write(path, x.Data)
				}
				a.update(func() {
					if !a.linkActive(f) || f.design != r {
						return
					}
					f.busy = false
					if err != nil {
						f.notice = err.Error()
						return
					}
					switch kind {
					case "image":
						if err = r.doc.Import(data); err != nil {
							f.notice = err.Error()
							return
						}
						r.change(len(r.doc.Layers) - 1)
					case "open":
						r.doc = doc
						r.change(len(doc.Layers) - 1)
						r.dirty = false
						r.mode = ""
						f.notice = "已打开可编辑源稿。"
					default:
						if kind == "json" || kind == "vetd" {
							r.dirty = false
						}
						f.notice = "已保存到本机 · " + filepath.Base(path)
					}
				})
			}()
		})
	}()
}

func (r *designRoom) add(kind string) error {
	l := design.Layer{Kind: kind, X: 120, Y: 120, W: 320, H: 180, Color: 0x237764}
	if kind == "text" {
		l.Text = "标题"
		l.Color = 0x152939
		l.H = 72
		l.W = 720
	}
	if err := r.doc.Add(l); err != nil {
		return err
	}
	r.change(len(r.doc.Layers) - 1)
	return nil
}
func (r *designRoom) setText(v string) error {
	if len(v) > 2048 {
		return errors.New("文字不能超过 2048 字节。")
	}
	r.doc.Begin()
	r.doc.Layers[r.selected].Text = v
	r.change(r.selected)
	return nil
}
