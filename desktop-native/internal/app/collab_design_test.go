package app

import (
	"context"
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/api"
	"github.com/yetone/alma/desktop-native/internal/collab"
	"github.com/yetone/alma/desktop-native/internal/design"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabDesignOfflineBeforeStage(t *testing.T) {
	t.Setenv("ALMA_DISABLE_DESIGN", "")
	a, _ := liveApp()
	a.client = api.NewClient("http://127.0.0.1:23001")
	s := &a.collab
	s.shown, s.panel = true, "https://panel.invalid/"
	s.native.connected = true
	s.native.session = &collab.SessionState{Session: collab.SessionView{UserID: "owner"}}
	id := linkIdentity{User: "owner", Project: "project", Task: "poster", Version: "7"}
	path := filepath.Join(t.TempDir(), "receipt.json")
	open := func(target linkIdentity, resolved linkIdentity, ok bool) *linkFlow {
		f := &linkFlow{current: a.current, key: a.linkKey(), action: "design", target: target, design: &designRoom{pending: designRequest{op: "open", path: path}}}
		s.links.flow = f
		a.applyLinkResolved(f, resolved, ok)
		return f
	}
	f := open(id, id, true)
	if f.design.designDraft == nil {
		t.Fatal(s.status)
	}
	if err := f.design.add("text"); err != nil {
		t.Fatal(err)
	}
	f.design.pending = designRequest{op: "stage", path: path, identity: id}
	a.applyLinkResolved(f, linkIdentity{}, false)
	if s.links.flow != nil {
		t.Fatal("unverified editor remained visible")
	}
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("unexpected upload intent")
	}
	other := id
	other.Task = "another"
	if r := open(other, other, true).design; r.designDraft == nil || len(r.doc.Layers) != 0 {
		t.Fatal("draft crossed tasks")
	}
	if r := open(id, linkIdentity{}, false).design; r.designDraft != nil {
		t.Fatal("failed verification restored draft")
	}
	r := open(id, id, true).design
	if r.designDraft == nil || !r.dirty || len(r.doc.Layers) != 1 || r.pending.op != "" || r.preview.Data != nil {
		t.Fatal("lost draft or replayed intent")
	}
}

func TestCollabDesignCanvas(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	a, _ := liveApp()
	d := design.New()
	r := &designRoom{designDraft: &designDraft{doc: d}, selected: -1}
	f := &linkFlow{target: linkIdentity{Project: "demo", Task: "poster", Version: "5", User: "artist"}, design: r}
	a.collab.panel = "https://panel.invalid/"
	tt := ui.NewTester(func(c *ui.Context) { a.designView(c, theme.Light(), f) }, 1050, 645)
	tt.Frame()
	tt.Frame()
	click := func(s string) {
		t.Helper()
		if err := tt.Click(s); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
	}
	click("矩形")
	rect, ok := tt.Find("图层 1")
	if !ok {
		t.Fatal(tt.Texts())
	}
	x, y := rect.X+30, rect.Y+30
	tt.Press(x, y)
	tt.Move(x+42, y+26)
	tt.Release(x+42, y+26)
	tt.Frame()
	if d.Layers[0].X <= 120 || d.Layers[0].Y <= 120 {
		t.Fatal("drag", d.Layers[0], rect)
	}
	click("撤销")
	if d.Layers[0].X != 120 {
		t.Fatal("drag not undone")
	}
	click("记录当前版本")
	click("文字")
	click("恢复版本 1")
	if len(d.Layers) != 1 {
		t.Fatal(d.Layers)
	}
	click("重做")
	click("文字")
	shot := func(name string) {
		if dir := os.Getenv("ALMA_DESIGN_SHOTS"); dir != "" {
			h, err := os.Create(filepath.Join(dir, name+".png"))
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			if e := png.Encode(h, tt.Image()); e != nil {
				t.Fatal(e)
			}
		}
	}
	shot("design")
	click("预览 PNG")
	if r.preview.Destination != "submission" || len(r.preview.Data) == 0 {
		t.Fatal("missing private preview")
	}
	shot("review")
	click("改为发布节点评论")
	if r.preview.Destination != "comment" {
		t.Fatal("wrong scope")
	}
	click("返回编辑")
	click("预览 PDF")
	if r.preview.Destination != "submission" || f.busy {
		t.Fatal("public setting persisted or sent")
	}
}

func TestCollabDesignAttachmentIdentity(t *testing.T) {
	first := designAsset{FileID: "first", Name: "logo.png", Size: 12}
	second := designAsset{FileID: "second", Name: "logo.png", Size: 12}
	current := designFiles{Files: []designAsset{first}}
	task := designTask{CurrentSubmission: current, History: []designFiles{current}, Comments: []designFiles{{Mine: true, Files: []designAsset{second}}}}
	files := task.assets()
	if len(files) != 2 || files[0] != first || files[1] != second || task.published(first.FileID, "comment") || task.published(second.FileID, "submission") {
		t.Fatal("mixed current, history or public identities", files)
	}
}

func TestCollabDesignWriteGuards(t *testing.T) {
	const fid = "11111111-1111-4111-8111-111111111111"
	q := designRequest{path: filepath.Join(t.TempDir(), "receipt.json"), identity: linkIdentity{User: "u", Project: "p", Task: "t", Version: "2"}, export: designExport{Name: "art.png", Destination: "submission", Data: []byte("abc")}}
	uid, version := "other", "2"
	writes := 0
	lost := true
	published := false
	var upload string
	call := func(_ context.Context, name string, args, out any) error {
		var result string
		switch name {
		case "whoami":
			result = `{"userId":"` + uid + `","token":{"scopes":["panel:read","panel:write"],"projectIds":["p"]}}`
		case "get_task":
			task := out.(*designTask)
			task.ProjectID = "p"
			task.TaskID = "t"
			task.Version = json.Number(version)
			task.Deliverable = "Files"
			task.YouCan.Submit = true
			if published {
				task.History = []designFiles{{Files: []designAsset{{FileID: fid}}}}
			}
			return nil
		case "post_file":
			writes++
			a := args.(map[string]any)
			id := a["uploadId"].(string)
			if a["destination"] != "submission" || a["version"] != json.Number("2") || upload != "" && upload != id {
				t.Fatal("changed upload")
			}
			upload = id
			if lost {
				lost = false
				return errWorkAgent
			}
			result = `{"fileId":"` + fid + `","size":3,"name":"art.png","destination":"submission"}`
		case "submit_task":
			writes++
			published = true
			version = "3"
			return errWorkAgent
		default:
			t.Fatalf("unexpected %s", name)
		}
		return json.Unmarshal([]byte(result), out)
	}
	run := func(op string) error {
		q.op = op
		reply, e := q.execute(t.Context(), call)
		q.prior = reply.receipt
		return e
	}
	if run("stage") == nil || writes != 0 {
		t.Fatal("wrong identity")
	}
	uid = "u"
	version = "3"
	if run("stage") != errDesignVersion || writes != 0 {
		t.Fatal("stale task")
	}
	version = "2"
	if run("stage") == nil || run("stage") != nil || q.prior.FileID != fid {
		t.Fatal("same-key retry failed")
	}
	q.export.Destination = "comment"
	if run("publish") == nil || writes != 2 {
		t.Fatal("published review attachment in comment")
	}
	q.export.Destination = "submission"
	if run("publish") != errDesignUnknown || !q.prior.Unknown {
		t.Fatal("lost receipt not protected")
	}
	q.identity.Version = "3"
	if run("check") != nil || q.prior.UploadID != "" || writes != 3 {
		t.Fatal("result not reconciled")
	}
}
