package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

// collabApplyNativeOfferPull prefills a verified PR draft directly into the
// native task drawer without submitting, approving, or touching any WebView bridge.
func (a *App) collabApplyNativeOfferPull(p workProof, pullNumber, pullHead string) {
	s := &a.collab
	n := &s.native
	if !s.hasActiveSession() || n.session == nil || n.session.Session.UserID != p.User || n.ws.preview.client != nil {
		s.dropFlow()
		s.status = "当前会话不可用或已切换，未能带入 PR 草稿。"
		return
	}
	s.dropFlow()
	s.shown = true
	a.collabNavTo(collabNavEntry{
		Kind:           routeProject,
		ProjectID:      p.Project,
		Tab:            "tasks",
		TaskID:         p.Task,
		Filter:         "active",
		DeadlineFilter: "all",
	})
	ts := &n.ws.task
	prURL := p.URL + "pulls/" + pullNumber
	ts.subManualPRURL = prURL
	if ts.detail != nil && ts.detail.Task.ID == p.Task && ts.detail.Task.Deliverable == "Link" {
		ts.subLink = prURL
	}
	ts.notice = fmt.Sprintf("已将 PR #%s（head %s）带入交付草稿，尚未提交。", pullNumber, shortHash(pullHead))
}

// collabOpenNativeTaskSubflow opens P4/P6-02/P7/P8 subflows directly from the
// native task drawer after re-verifying the live Association with CollabPanel.
func (a *App) collabOpenNativeTaskSubflow(projectID, taskID, subflow string, quote workQuote) {
	s := &a.collab
	n := &s.native
	if !s.hasActiveSession() || n.session == nil || n.session.Client == nil || n.ws.preview.client != nil {
		return
	}
	gen, client := n.gen, n.session.Client
	retY := n.ws.mainScroll.Y
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 10*time.Second)
	go func() {
		defer cancel()
		assoc, err := client.Association(ctx, projectID, taskID)
		a.update(func() {
			if n.gen != gen || !s.hasActiveSession() || n.session == nil || n.ws.preview.client != nil {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				n.errText = "无法核对任务关联权限：" + err.Error()
				return
			}
			ident := assocToLinkIdentity(assoc)
			if ident.User != n.session.Session.UserID || ident.Task == "" {
				n.errText = "任务或登录身份已变化，请刷新后重试。"
				return
			}
			if (subflow == "assist" || subflow == "design") && ident.Archived {
				n.errText = "任务已归档，无法发起新的编辑或 AI 交付。"
				return
			}
			s.dropFlow()
			s.links.returnScrollY = retY
			s.links.selection.Epoch++
			s.links.selection.User = ident.User
			s.links.selection.Project = ident.Project
			s.links.selection.Task = ident.Task
			s.links.selection.Version = ident.Version
			subKey := func() string {
				if k := a.linkKey(); k != "" {
					return k
				}
				return linkStoreKey("http://127.0.0.1:23001", s.panel, ident.User)
			}
			switch subflow {
			case "assist":
				s.links.flow = &linkFlow{target: ident, assist: true, quote: quote, directFromTask: true}
			case "design":
				key := subKey()
				book, _ := readLinks(key)
				f := &linkFlow{key: key, current: a.current, book: book, target: ident, design: &designRoom{}, directFromTask: true}
				s.links.flow = f
				a.designRequest(f, "open", designAsset{})
			case "swarm":
				key := subKey()
				book, _ := readLinks(key)
				f := &linkFlow{key: key, current: a.current, book: book, target: ident, swarm: &swarmRoom{selected: map[string]bool{}, purpose: "discuss"}, directFromTask: true}
				s.links.flow = f
				a.swarmSend(f, []swarmRequest{{Op: "sync"}}, nil)
			case "learning":
				key := subKey()
				book, _ := readLinks(key)
				f := &linkFlow{key: key, current: a.current, book: book, target: ident, directFromTask: true}
				s.links.flow = f
				a.openLearning(f, "")
			}
		})
	}()
}

// nativeDesignCall adapts the unified native collab.Client session to the
// existing designCall interface so P6-02 Design runs with zero WebView cookies
// and zero external personal Agent token files.
func nativeDesignCall(nc *collab.Client, bound linkIdentity) designCall {
	type cachedMeta struct {
		name string
		size int
	}
	var mu sync.Mutex
	fileMeta := map[string]cachedMeta{}
	fileData := map[string][]byte{}

	mapErr := func(err error) error {
		if err == nil {
			return nil
		}
		var apiErr *collab.APIError
		if errors.As(err, &apiErr) {
			if apiErr.Code != "" {
				return panelRefusal(apiErr.Code)
			}
			if apiErr.Status == 401 || apiErr.Status == 403 {
				return errDesignAuth
			}
		}
		return errWorkAgent
	}

	toDesignAssets := func(list []collab.AttachmentView) []designAsset {
		if len(list) == 0 {
			return nil
		}
		out := make([]designAsset, 0, len(list))
		mu.Lock()
		for _, att := range list {
			fileMeta[att.FileID] = cachedMeta{name: att.Name, size: att.Size}
			out = append(out, designAsset{FileID: att.FileID, Name: att.Name, Size: att.Size})
		}
		mu.Unlock()
		return out
	}

	readArgString := func(m map[string]any, key string) string {
		if v, ok := m[key].(string); ok {
			return v
		}
		return ""
	}
	readArgStrings := func(m map[string]any, key string) []string {
		switch v := m[key].(type) {
		case []string:
			return v
		case []any:
			out := make([]string, 0, len(v))
			for _, x := range v {
				if s, ok := x.(string); ok {
					out = append(out, s)
				}
			}
			return out
		}
		return nil
	}

	return func(ctx context.Context, name string, args any, out any) error {
		switch name {
		case "whoami":
			sess, _, err := nc.RefreshSession(ctx, collab.AuthProviders{})
			if err != nil {
				return mapErr(err)
			}
			assoc, err := nc.Association(ctx, bound.Project, bound.Task)
			if err != nil {
				return mapErr(err)
			}
			if sess.UserID != bound.User || sess.MustChangePassword || assoc.UserID != bound.User || assoc.ProjectID != bound.Project || assoc.Archived {
				return errDesignAuth
			}
			b, _ := json.Marshal(map[string]any{
				"userId": sess.UserID,
				"token": map[string]any{
					"scopes":     []string{"panel:read", "panel:write"},
					"projectIds": []string{bound.Project},
				},
			})
			return json.Unmarshal(b, out)

		case "get_task":
			m, _ := args.(map[string]string)
			projectID, taskID := m["projectId"], m["taskId"]
			detail, err := nc.TaskDetail(ctx, projectID, taskID, nil)
			if err != nil {
				return mapErr(err)
			}
			allHistory := append([]collab.TaskSubmissionView(nil), detail.History...)
			before := detail.NextBefore
			for page := 0; page < 8 && before != nil; page++ {
				more, merr := nc.TaskDetail(ctx, projectID, taskID, before)
				if merr != nil {
					return mapErr(merr)
				}
				allHistory = append(allHistory, more.History...)
				before = more.NextBefore
			}
			comments := make([]designFiles, 0, len(detail.Comments))
			for _, cm := range detail.Comments {
				comments = append(comments, designFiles{Files: toDesignAssets(cm.Attachments), Mine: cm.Mine})
			}
			history := make([]designFiles, 0, len(allHistory))
			for _, h := range allHistory {
				var revFiles []designAsset
				if h.Review != nil {
					revFiles = toDesignAssets(h.Review.Attachments)
				}
				history = append(history, designFiles{Files: toDesignAssets(h.Attachments), ReviewFiles: revFiles})
			}
			dt := designTask{
				ProjectID:         detail.ProjectID,
				TaskID:            detail.Task.ID,
				Deliverable:       detail.Task.Deliverable,
				Version:           json.Number(strconv.FormatInt(int64(detail.Task.Version), 10)),
				DescriptionFiles:  toDesignAssets(detail.DescriptionAttachments),
				CurrentSubmission: designFiles{Files: toDesignAssets(detail.CurrentAttachments)},
				Comments:          comments,
				History:           history,
			}
			dt.YouCan.Submit = detail.Capabilities.CanSubmit
			dt.YouCan.Comment = detail.Capabilities.CanComment
			if dst, ok := out.(*designTask); ok {
				*dst = dt
				return nil
			}
			b, _ := json.Marshal(dt)
			return json.Unmarshal(b, out)

		case "get_file":
			m, _ := args.(map[string]any)
			projectID := readArgString(m, "projectId")
			fileID := readArgString(m, "fileId")
			offset, _ := m["offset"].(int)
			count, _ := m["count"].(int)
			if count <= 0 {
				count = 1 << 20
			}
			mu.Lock()
			data, cached := fileData[fileID]
			meta := fileMeta[fileID]
			mu.Unlock()
			if !cached {
				var err error
				data, err = nc.DownloadFile(ctx, projectID, fileID)
				if err != nil {
					return mapErr(err)
				}
				mu.Lock()
				fileData[fileID] = data
				mu.Unlock()
			}
			if meta.size > 0 && len(data) != meta.size {
				return errDesignAuth
			}
			if offset < 0 || offset > len(data) {
				return errDesignAuth
			}
			end := min(len(data), offset+count)
			var nextOffset *int
			if end < len(data) {
				v := end
				nextOffset = &v
			}
			block := map[string]any{
				"fileId":        fileID,
				"name":          meta.name,
				"size":          len(data),
				"offset":        offset,
				"nextOffset":    nextOffset,
				"contentBase64": data[offset:end],
			}
			b, _ := json.Marshal(block)
			return json.Unmarshal(b, out)

		case "post_file":
			m, _ := args.(map[string]any)
			projectID := readArgString(m, "projectId")
			taskID := readArgString(m, "taskId")
			dest := readArgString(m, "destination")
			uploadID := readArgString(m, "uploadId")
			fileName := readArgString(m, "name")
			data, _ := m["contentBase64"].([]byte)
			var expectedVer *collab.Int64
			if dest == "submission" {
				if jn, ok := m["version"].(json.Number); ok {
					if v, perr := strconv.ParseInt(jn.String(), 10, 64); perr == nil {
						cv := collab.Int64(v)
						expectedVer = &cv
					}
				}
			}
			att, err := nc.UploadAttachment(ctx, projectID, taskID, expectedVer, uploadID, fileName, data)
			if err != nil {
				return mapErr(err)
			}
			mu.Lock()
			fileMeta[att.FileID] = cachedMeta{name: att.Name, size: att.Size}
			mu.Unlock()
			reply := map[string]any{
				"fileId":      att.FileID,
				"destination": dest,
				"name":        att.Name,
				"size":        att.Size,
				"attached":    false,
			}
			b, _ := json.Marshal(reply)
			return json.Unmarshal(b, out)

		case "submit_task":
			m, _ := args.(map[string]any)
			projectID := readArgString(m, "projectId")
			taskID := readArgString(m, "taskId")
			var ver collab.Int64
			if jn, ok := m["version"].(json.Number); ok {
				v, perr := strconv.ParseInt(jn.String(), 10, 64)
				if perr != nil {
					return errDesignAuth
				}
				ver = collab.Int64(v)
			}
			payload := map[string]any{
				"projectId":       projectID,
				"nodeId":          taskID,
				"expectedVersion": ver,
				"attachmentIds":   readArgStrings(m, "attachmentIds"),
			}
			if note := strings.TrimSpace(readArgString(m, "note")); note != "" {
				payload["note"] = note
			}
			var rec collab.CommandReceipt
			if err := nc.ExecuteCommand(ctx, "task.submit", collab.NewUUID(), payload, "", &rec); err != nil {
				return mapErr(err)
			}
			return json.Unmarshal(rec.Result, out)

		case "comment_task":
			m, _ := args.(map[string]any)
			projectID := readArgString(m, "projectId")
			taskID := readArgString(m, "taskId")
			payload := map[string]any{
				"projectId":     projectID,
				"nodeId":        taskID,
				"attachmentIds": readArgStrings(m, "attachmentIds"),
				"body":          readArgString(m, "body"),
			}
			var rec collab.CommandReceipt
			if err := nc.ExecuteCommand(ctx, "task.comment.add", collab.NewUUID(), payload, "", &rec); err != nil {
				return mapErr(err)
			}
			return json.Unmarshal(rec.Result, out)
		}
		return errDesignAuth
	}
}
