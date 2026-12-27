package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/yetone/alma/desktop-native/internal/design"
)

type designAsset struct {
	FileID, Name string
	Size         int
}
type designFiles struct {
	Files, ReviewFiles []designAsset
	Mine               bool
}
type designTask struct {
	ProjectID, TaskID, Deliverable string
	Version                        json.Number
	DescriptionFiles               []designAsset
	CurrentSubmission              designFiles
	Comments, History              []designFiles
	YouCan                         struct{ Submit, Comment bool }
}

func (t designTask) assets() []designAsset {
	out := slices.Clone(t.DescriptionFiles)
	out = append(out, t.CurrentSubmission.Files...)
	for _, c := range t.Comments {
		out = append(out, c.Files...)
	}
	for _, h := range t.History {
		out = append(out, h.Files...)
		out = append(out, h.ReviewFiles...)
	}
	// A returned submission can be present both as current and in history.
	seen := make(map[string]bool, len(out))
	return slices.DeleteFunc(out, func(asset designAsset) bool {
		if seen[asset.FileID] {
			return true
		}
		seen[asset.FileID] = true
		return false
	})
}
func (t designTask) published(id, dest string) bool {
	has := func(files []designAsset) bool {
		return slices.ContainsFunc(files, func(f designAsset) bool { return f.FileID == id && id != "" })
	}
	if dest == "comment" {
		for _, c := range t.Comments {
			if c.Mine && has(c.Files) {
				return true
			}
		}
		return false
	}
	if has(t.CurrentSubmission.Files) {
		return true
	}
	for _, h := range t.History {
		if has(h.Files) {
			return true
		}
	}
	return false
}

var errDesignAuth = errors.New("请为当前账号和项目配置专用 Design 令牌，检查服务连接和任务权限。")
var errDesignVersion = errors.New("任务版本已变化。请返回任务重新打开，再核实上一次交付。")
var errDesignUnknown = errors.New("未取得有效回执。请先核实发布状态，不要重复提交。")

type designCall func(context.Context, string, any, any) error

func designAgent(panel string, i linkIdentity) (designCall, error) {
	if collabBase(panel) != panel {
		return nil, errDesignAuth
	}
	if nc := collabNativeClient(panel, i.User); nc != nil {
		return nativeDesignCall(nc, i), nil
	}
	ag, e := panelAgentFor(os.Getenv("ALMA_DESIGN_MCP_FILE"), panel, i)
	if e != nil {
		return nil, errDesignAuth
	}
	return ag.call, nil
}
func designRead(ctx context.Context, call designCall, i linkIdentity, write bool) (designTask, error) {
	var me struct {
		UserID string
		Token  struct{ Scopes, ProjectIDs []string }
	}
	var t designTask
	if call(ctx, "whoami", struct{}{}, &me) != nil || me.UserID != i.User || !slices.Equal(me.Token.ProjectIDs, []string{i.Project}) {
		return t, errDesignAuth
	}
	scopes := me.Token.Scopes
	if !slices.Contains(scopes, "panel:read") || write && !slices.Contains(scopes, "panel:write") || slices.ContainsFunc(scopes, func(v string) bool { return v != "panel:read" && v != "panel:write" }) {
		return t, errDesignAuth
	}
	if call(ctx, "get_task", map[string]string{"projectId": i.Project, "taskId": i.Task}, &t) != nil || t.ProjectID != i.Project || t.TaskID != i.Task {
		return designTask{}, errDesignAuth
	}
	if t.Version.String() != i.Version {
		return designTask{}, errDesignVersion
	}
	return t, nil
}
func designDownload(ctx context.Context, call designCall, i linkIdentity, t designTask, file designAsset) ([]byte, error) {
	if !slices.Contains(t.assets(), file) || !validLinkID.MatchString(file.FileID) || file.Size <= 0 || file.Size > design.MaxAsset {
		return nil, design.ErrImage
	}
	data := make([]byte, 0, file.Size)
	for len(data) < file.Size {
		var block struct {
			FileID, Name  string
			Size, Offset  int
			NextOffset    *int
			ContentBase64 []byte
		}
		if call(ctx, "get_file", map[string]any{"projectId": i.Project, "fileId": file.FileID, "offset": len(data), "count": 1 << 20}, &block) != nil || block.FileID != file.FileID || block.Name != file.Name || block.Size != file.Size || block.Offset != len(data) || len(block.ContentBase64) == 0 || len(block.ContentBase64) > file.Size-len(data) {
			return nil, errDesignAuth
		}
		data = append(data, block.ContentBase64...)
		if (block.NextOffset == nil) != (len(data) == file.Size) || block.NextOffset != nil && *block.NextOffset != len(data) {
			return nil, errDesignAuth
		}
	}
	return data, nil
}

type designExport struct {
	Name, Destination string
	Data              []byte
	fingerprint       string
}

func (x designExport) digest() string {
	if x.fingerprint != "" {
		return x.fingerprint
	}
	return fmt.Sprintf("%x", sha256.Sum256(x.Data))
}

// The durable receipt has no file bytes, paths, notes or credentials. There
// is at most one outstanding upload per task and account across windows.
type designReceipt struct {
	Version, Destination, Name, Digest, UploadID, FileID string
	Unknown, Expired                                     bool
}

func (r designReceipt) matches(i linkIdentity, x designExport) bool {
	return r.Version == i.Version && r.Destination == x.Destination && r.Name == x.Name && r.Digest == x.digest()
}
func designReceiptPath(key string, i linkIdentity) string {
	if cvLocalPath() == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(cvLocalPath()), "design-receipts", linkDigest(key, i.Project, i.Task)+".json")
}
func loadDesignReceipt(path string) (designReceipt, error) {
	var r designReceipt
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return r, nil
	}
	if e != nil || json.Unmarshal(b, &r) != nil || !validLinkID.MatchString(r.UploadID) || r.FileID != "" && !validLinkID.MatchString(r.FileID) || r.Destination != "submission" && r.Destination != "comment" {
		return r, errors.New("无法读取设计交付记录，请检查本机配置。")
	}
	return r, nil
}
func (r designReceipt) save(path string) error {
	if path == "" {
		return errDesignAuth
	}
	if r.UploadID == "" {
		if e := os.Remove(path); e != nil && !os.IsNotExist(e) {
			return e
		}
		return nil
	}
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	b, _ := json.Marshal(r)
	return design.Write(path, b)
}

var designWrites sync.Map

type designRequest struct {
	op, path string
	identity linkIdentity
	asset    designAsset
	export   designExport
	prior    designReceipt
}
type designReply struct {
	receipt designReceipt
	assets  []designAsset
	data    []byte
	notice  string
}

func (q designRequest) execute(ctx context.Context, call designCall) (designReply, error) {
	var out designReply
	if _, busy := designWrites.LoadOrStore(q.path, true); busy {
		return out, errors.New("另一个窗口正在核实此次交付。")
	}
	defer designWrites.Delete(q.path)
	i, x := q.identity, q.export
	t, err := designRead(ctx, call, i, q.op == "stage" || q.op == "publish")
	if err != nil {
		return out, err
	}
	if q.op == "assets" {
		out.assets = t.assets()
		return out, nil
	}
	if q.op == "download" {
		out.data, err = designDownload(ctx, call, i, t, q.asset)
		return out, err
	}
	r, err := loadDesignReceipt(q.path)
	if err != nil {
		return out, err
	}
	out.receipt = r
	if r.UploadID != "" && t.published(r.FileID, r.Destination) {
		out.notice = "已核实审核交付。"
		if r.Destination == "comment" {
			out.notice = "已核实公开评论。"
		}
		out.receipt = designReceipt{}
		return out, out.receipt.save(q.path)
	}
	if q.op == "check" {
		switch {
		case r.Unknown && r.Version == i.Version && r.FileID != "":
			// A staged file can only be bound once. A human can retry that
			// same ID after reconciliation, never silently issue a new upload.
			out.receipt.Unknown = false
			out.notice = "未查到发布记录。可再次确认发布同一暂存附件，不会重新上传。"
			return out, out.receipt.save(q.path)
		case r.Unknown:
			out.notice = "尚未在可见记录中找到该附件。请核对任务历史，暂不重发。"
		case r.UploadID == "":
			out.notice = "没有待核实的交付。"
		case r.Expired || r.Version != i.Version:
			out.notice = "未发现已发布记录。暂存过期或任务已更新，请取消旧暂存后重新预览。"
		case r.FileID != "":
			out.notice = "文件已暂存，尚未发布。"
		default:
			out.notice = "暂存结果未知。请使用完全相同的文件重试。"
		}
		return out, nil
	}
	if r != q.prior {
		return out, errors.New("交付记录已变化，请核实后重新确认。")
	}
	if r.Unknown {
		return out, errDesignUnknown
	}
	if q.op == "cancel" {
		out.receipt = designReceipt{}
		out.notice = "已取消本地交付。未发布的暂存文件由服务端到期清理。"
		return out, out.receipt.save(q.path)
	}
	if r.UploadID != "" && (!r.matches(i, x) || r.Expired) {
		return out, errors.New("已有不同或过期的暂存，请核实后取消旧暂存。")
	}
	if len(x.Data) == 0 || x.Destination != "submission" && x.Destination != "comment" {
		return out, errDesignAuth
	}
	if x.Destination == "submission" && (!t.YouCan.Submit || t.Deliverable != "Files") {
		return out, errors.New("此任务当前不允许文件交付，请核对交付类型和执行状态。")
	}
	if x.Destination == "comment" && !t.YouCan.Comment {
		return out, errDesignAuth
	}
	args := map[string]any{"projectId": i.Project, "taskId": i.Task}
	if x.Destination == "submission" {
		args["version"] = t.Version
	}
	if q.op == "stage" && r.FileID == "" {
		if r.UploadID == "" {
			r = designReceipt{Version: i.Version, Destination: x.Destination, Name: x.Name, Digest: x.digest(), UploadID: qwPaUUID()}
			if err = r.save(q.path); err != nil {
				return out, err
			}
			out.receipt = r
		}
		args["uploadId"] = r.UploadID
		args["destination"] = x.Destination
		args["name"] = x.Name
		args["contentBase64"] = x.Data
		var file struct {
			FileID, Destination, Name string
			Size                      int
			Attached                  bool
		}
		if err = call(ctx, "post_file", args, &file); err != nil {
			if err == panelRefusal("FILE_UPLOAD_EXPIRED") {
				out.receipt.Expired = true
				if e := out.receipt.save(q.path); e != nil {
					return out, e
				}
			}
			if err == errWorkAgent {
				return out, errors.New("暂存未确认。重试会沿用原上传编号。")
			}
			return out, err
		}
		if !validLinkID.MatchString(file.FileID) || file.Attached || file.Name != x.Name || file.Size != len(x.Data) || file.Destination != x.Destination {
			return out, errDesignUnknown
		}
		out.receipt.FileID = file.FileID
		out.notice = "已暂存，尚未发布。请确认接收范围。"
		return out, out.receipt.save(q.path)
	}
	if q.op != "publish" || r.FileID == "" {
		return out, errDesignAuth
	}
	args["attachmentIds"] = []string{r.FileID}
	tool := "submit_task"
	if r.Destination == "comment" {
		tool = "comment_task"
		args["body"] = "设计预览 · " + r.Name
	} else {
		args["note"] = "设计稿 · " + r.Name
	}
	r.Unknown = true
	if err = r.save(q.path); err != nil {
		return out, err
	}
	out.receipt = r
	var ack struct{ SubmissionID, CommentID string }
	err = call(ctx, tool, args, &ack)
	if code, ok := err.(panelRefusal); ok && code != "STORAGE_UNAVAILABLE" {
		out.receipt.Unknown = false
		out.receipt.Expired = code == "FILE_ATTACHMENT_UNAVAILABLE" || code == "FILE_UPLOAD_EXPIRED"
		if e := out.receipt.save(q.path); e != nil {
			return out, e
		}
		return out, code
	}
	if err != nil || tool == "submit_task" && !validLinkID.MatchString(ack.SubmissionID) || tool == "comment_task" && !validLinkID.MatchString(ack.CommentID) {
		return out, errDesignUnknown
	}
	out.notice = "已提交审核，未发到评论。"
	if tool == "comment_task" {
		out.notice = "已发布到节点评论。"
	}
	out.receipt = designReceipt{}
	return out, out.receipt.save(q.path)
}

func designImageName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png":
		return true
	}
	return false
}
