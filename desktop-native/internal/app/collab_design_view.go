package app

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/design"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func (a *App) designView(c *ui.Context, p *theme.Palette, f *linkFlow) {
	r := f.design
	button := func(id, label string, v btnVariant) bool {
		return mgBtn(c.Key(id), p, btnOpt{V: v, Label: label, Sm: true, Disabled: f.busy}).Clicked()
	}
	text := func(v string) { ui.Text(c, v).FontSize(13).TextColor(p.Foreground).Wrap().FillWidth() }
	cp := a.collabTheme(p)
	ui.Column(c.Key("design")).FillWidth().Grow(1).MinHeight(0).Gap(10).Padding(12).Background(cp.shell).Children(func() {
		if f.busy || r.designDraft == nil {
			text("正在核对任务或处理文件…")
			return
		}
		doc := r.doc
		ui.Row(c).Padding(6, 10).Gap(6).AlignItems(ui.Center).FillWidth().Wrap().Radius(10).Background(cp.surface).Border(1, cp.line).Children(func() {
			if mgBtn(c.Key("back"), p, btnOpt{Label: "返回任务", V: btnGhost, Icon: cpIcArrowLeft, Sm: true}).Clicked() {
				if r.dirty {
					r.confirm = "leave"
				} else {
					a.collabLeaveFlow()
				}
				return
			}
			ui.Text(c, "Design").FontSize(16).FontWeight(600).TextColor(p.Foreground)
			ui.Text(c, "任务 v"+f.target.Version).TextColor(p.MutedForeground)
			ui.Box(c).Grow(1)
			if r.mode == "preview" {
				if button("edit", "返回编辑", btnOutline) {
					r.mode = ""
					r.preview = designExport{}
					r.confirm = ""
				}
				return
			}
			for _, item := range []struct{ id, label string }{{"open", "打开源稿"}, {"json", "保存源稿"}, {"vetd", "另存 .vetd"}, {"png", "导出 PNG"}, {"pdf", "导出 PDF"}} {
				if button(item.id, item.label, btnOutline) {
					if item.id == "open" && r.dirty {
						r.confirm = "open"
					} else {
						r.confirm = ""
						a.designDialog(f, item.id)
					}
					return
				}
			}
		})
		if f.notice != "" {
			text(f.notice)
		}
		if r.confirm == "leave" {
			text("源稿未保存。离开后切换页面、退出登录或关闭窗口会丢失编辑。")
			ui.Row(c).Gap(6).Children(func() {
				if button("stay", "继续编辑", btnOutline) {
					r.confirm = ""
				}
				if button("leave", "仍然返回任务", btnGhost) {
					a.collabLeaveFlow()
				}
			})
			return
		}
		if r.confirm == "open" {
			text("打开另一份源稿会放弃未保存的编辑。也可先保存源稿。")
			ui.Row(c).Gap(6).Children(func() {
				if button("cancel-open", "取消", btnGhost) {
					r.confirm = ""
				}
				if button("replace", "选择文件并替换", btnOutline) {
					r.confirm = ""
					a.designDialog(f, "open")
				}
			})
			return
		}
		ui.Row(c).Grow(1).MinHeight(0).FillWidth().Gap(12).Children(func() {
			ui.Column(c.Key("stage")).Grow(1).MinWidth(0).FillHeight().Gap(8).Children(func() {
				if r.mode != "preview" {
					ui.Row(c).Gap(5).Wrap().Children(func() {
						for _, item := range []struct{ kind, label string }{{"text", "文字"}, {"rect", "矩形"}} {
							if button(item.kind, item.label, btnOutline) {
								if e := r.add(item.kind); e != nil {
									f.notice = e.Error()
								}
							}
						}
						if button("local", "本机图片", btnOutline) {
							a.designDialog(f, "image")
						}
						if button("assets", "任务素材", btnOutline) {
							a.designRequest(f, "assets", designAsset{})
						}
						if button("undo", "撤销", btnGhost) {
							doc.Undo()
							r.change(len(doc.Layers) - 1)
						}
						if button("redo", "重做", btnGhost) {
							doc.Redo()
							r.change(len(doc.Layers) - 1)
						}
					})
				}
				r.canvas(c, p)
				status := "960 × 600  ·  离线画布"
				if r.dirty {
					status += "  ·  未保存，关闭窗口前请保存源稿"
				}
				text(status)
			})
			ui.Scroll(c.Key("inspector")).Width(238).FillHeight().MinHeight(0).Children(func() {
				ui.Column(c).FillWidth().Gap(8).Padding(4).Children(func() {
					if r.mode == "preview" {
						a.designPreview(f, text, button)
						return
					}
					if r.receipt.UploadID != "" {
						text("待核实 · " + r.receipt.Name + " · 任务 v" + r.receipt.Version)
						if button("check", "核实发布状态", btnOutline) {
							a.designRequest(f, "check", designAsset{})
						}
						if !r.receipt.Unknown && button("cancel-stage", "取消旧暂存", btnGhost) {
							a.designRequest(f, "cancel", designAsset{})
						}
					}
					ui.Row(c).Gap(4).Children(func() {
						for _, ext := range []string{"png", "pdf"} {
							if button("preview:"+ext, "预览 "+strings.ToUpper(ext), btnPrimary) {
								x, e := r.export(ext)
								if e != nil {
									f.notice = e.Error()
									return
								}
								r.preview = x
								r.mode = "preview"
								r.confirm = ""
								f.notice = ""
							}
						}
					})
					if r.mode == "assets" {
						text("任务图片 · 选择后才下载")
						found := false
						for _, asset := range r.assets {
							if !designImageName(asset.Name) {
								continue
							}
							found = true
							if button("asset:"+asset.FileID, asset.Name+" · "+artSize(int64(asset.Size)), btnOutline) {
								a.designRequest(f, "download", asset)
							}
						}
						if !found {
							text("没有可用的 PNG 或 JPEG。")
						}
						if button("layers", "返回图层", btnGhost) {
							r.mode = ""
						}
						return
					}
					text("版本 · 保存源稿时一并保存")
					if button("record", "记录当前版本", btnOutline) {
						if e := doc.SaveVersion(); e != nil {
							f.notice = e.Error()
						} else {
							r.dirty = true
							f.notice = "已记录版本 " + itoa(len(doc.Versions))
						}
					}
					for i := len(doc.Versions) - 1; i >= 0; i-- {
						if button("version:"+itoa(i), "恢复版本 "+itoa(i+1), btnGhost) {
							doc.Restore(i)
							r.change(len(doc.Layers) - 1)
						}
					}
					text("图层 · 拖动页面上的元素定位")
					for i := len(doc.Layers) - 1; i >= 0; i-- {
						l := doc.Layers[i]
						label := "图片"
						if l.Kind == "rect" {
							label = "矩形"
						} else if l.Kind == "text" {
							label = l.Text
						}
						v := btnGhost
						if i == r.selected {
							v = btnOutline
						}
						if button("layer:"+itoa(i), itoa(i+1)+"   "+label, v) {
							r.selectLayer(i)
						}
					}
					if r.selected < 0 || r.selected >= len(doc.Layers) {
						text("添加文字、矩形或图片开始设计。每页最多 64 层。 ")
						return
					}
					i := r.selected
					l := &doc.Layers[i]
					if l.Kind == "text" {
						artGInput(c.Key("caption:"+itoa(i)), p, &r.input, "单行文字", 32).Label("单行文字").FillWidth()
						if button("apply", "应用文字", btnOutline) {
							if e := r.setText(r.input); e != nil {
								f.notice = e.Error()
							}
						}
					}
					if l.Kind != "image" {
						ui.Row(c).Gap(6).Children(func() {
							for j, col := range []uint32{0x152939, 0xffffff, 0x237764, 0xf4b657, 0xc63f42, 0x3165bd} {
								sw := ui.Box(c.Key("ink:"+itoa(j))).Size(27, 27).Radius(5).Background(ui.RGBA(uint8(col>>16), uint8(col>>8), uint8(col), 1)).Label(fmt.Sprintf("颜色 #%06x", col)).Cursor(ui.CursorPointer)
								if l.Color == col {
									sw.Border(2, p.Foreground)
								} else {
									sw.Border(1, p.Border)
								}
								if sw.Clicked() {
									doc.Begin()
									l.Color = col
									r.change(i)
								}
							}
						})
					}
					for _, prop := range []struct {
						key string
						n   *int
					}{{"X", &l.X}, {"Y", &l.Y}, {"宽", &l.W}, {"高", &l.H}} {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, prop.key+"  "+itoa(*prop.n)).Width(65).TextColor(p.Foreground)
							for _, delta := range []int{-10, -1, 1, 10} {
								label := fmt.Sprintf("%+d", delta)
								if button(prop.key+label, label, btnGhost) {
									doc.Begin()
									*prop.n += delta
									l.Fit()
									r.change(i)
								}
							}
						})
					}
					ui.Row(c).Gap(6).Children(func() {
						if i > 0 && button("lower", "下移", btnOutline) {
							doc.Begin()
							doc.Layers[i], doc.Layers[i-1] = doc.Layers[i-1], doc.Layers[i]
							r.change(i - 1)
						}
						if i+1 < len(doc.Layers) && button("raise", "上移", btnOutline) {
							doc.Begin()
							doc.Layers[i], doc.Layers[i+1] = doc.Layers[i+1], doc.Layers[i]
							r.change(i + 1)
						}
						if button("remove", "删除图层", btnGhost) {
							doc.Begin()
							doc.Layers = slices.Delete(doc.Layers, i, i+1)
							r.change(len(doc.Layers) - 1)
						}
					})
				})
			})
		})
	})
}

func (r *designRoom) canvas(c *ui.Context, p *theme.Palette) {
	area := ui.Box(c.Key("board")).FillWidth().Grow(1).MinHeight(0).Clip().Background(p.Muted).AlignItems(ui.Center).Justify(ui.Center)
	b := area.Bounds()
	scale := min((b.W-24)/design.Width, (b.H-24)/design.Height)
	if scale <= 0 {
		if b.W == 0 && b.H == 0 {
			c.Invalidate()
		}
		return
	}
	if r.bitmap == nil {
		r.bitmap = ui.NewBitmap(r.image())
	}
	area.Children(func() {
		ui.Box(c.Key("sheet")).Size(design.Width*scale, design.Height*scale).Clip().Children(func() {
			ui.Image(c, r.bitmap).Fill().PassThrough()
			if r.mode == "preview" {
				return
			}
			held := false
			for i, l := range r.doc.Layers {
				el := ui.Box(c.Key("obj:"+itoa(i))).Absolute().Left(float32(l.X)*scale).Top(float32(l.Y)*scale).Size(float32(l.W)*scale, float32(l.H)*scale).Cursor(ui.CursorGrab).Label("图层 " + itoa(i+1))
				if i == r.selected {
					el.Border(1, ui.Hex("#3182ce"))
				}
				if dx, dy, ok := el.Dragged(); ok {
					held = true
					if r.selected != i {
						r.selectLayer(i)
					}
					if dx == 0 && dy == 0 {
						continue
					}
					if !r.dragging {
						r.doc.Begin()
						r.dragging = true
						r.dx = 0
						r.dy = 0
					}
					r.dx += dx / scale
					r.dy += dy / scale
					l.X += int(r.dx)
					l.Y += int(r.dy)
					r.dx -= float32(int(r.dx))
					r.dy -= float32(int(r.dy))
					l.Fit()
					r.doc.Layers[i] = l
					r.change(i)
					c.Invalidate()
				}
			}
			if !held {
				r.dragging = false
			}
		})
	})
}

func (a *App) designPreview(f *linkFlow, text func(string), button func(string, string, btnVariant) bool) {
	r := f.design
	x := r.preview
	i := f.target
	text("交付预览 · 仅发送当前页面")
	text(x.Name + " · " + artSize(int64(len(x.Data))))
	text("项目 " + i.Project + "\n任务 " + i.Task + " · v" + i.Version + "\n账号 " + i.User + "\n" + a.collab.panel)
	text("文件指纹 " + x.digest()[:12] + " · 不含源稿或版本历史")
	scope := "提交审核"
	if x.Destination == "comment" {
		scope = "公开评论"
		text("节点可见成员均可查看。评论发布后不可编辑或删除。")
	} else {
		text("交给审核人，不会发布到节点评论。")
	}
	if r.receipt.UploadID != "" {
		if button("verify", "核实发布状态", btnGhost) {
			a.designRequest(f, "check", designAsset{})
		}
		if r.receipt.Unknown || r.receipt.Expired {
			text("请先返回编辑页核对旧交付。 ")
			return
		}
		if !r.receipt.matches(i, x) {
			if r.receipt.Destination == "comment" && button("comment-again", "切换到公开评论预览", btnOutline) {
				r.preview.Destination = "comment"
			}
			text("另有暂存。请核对文件和范围，或返回编辑页取消旧暂存。 ")
			return
		}
		if r.receipt.FileID != "" {
			if button("publish", "确认"+scope, btnPrimary) {
				a.designRequest(f, "publish", designAsset{})
			}
			return
		}
	} else if x.Destination == "submission" {
		if button("public", "改为发布节点评论", btnOutline) {
			r.preview.Destination = "comment"
			return
		}
	} else if button("private", "改为提交审核", btnOutline) {
		r.preview.Destination = "submission"
		return
	}
	text("先暂存 24 小时，再单独确认发布。由本人项目令牌操作，记录为代理提交。")
	if button("stage", "确认暂存 · "+scope, btnPrimary) {
		a.designRequest(f, "stage", designAsset{})
	}
}
