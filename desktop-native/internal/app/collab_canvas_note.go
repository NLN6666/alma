package app

import (
	"context"
	"slices"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

// The inspector has its own detail request: opening it must not reset the drawer's
// pending command, pagination or file queue.
type canvasNote struct {
	detail          *collab.ProjectTaskDetail
	err             string
	draftedFiles    bool
	draftedMentions bool
}

func (a *App) loadCanvasNote(project, node string) {
	n := &a.collab.native
	cs := &n.ws.canvas
	if n.session == nil || n.ws.preview.client != nil || n.ws.syncProjID != project {
		return
	}
	state := &canvasNote{}
	cs.nodeNote = state
	cs.nodeUploads = make(uploadQueues)
	client, gen, editor := n.session.Client, n.gen, cs.editor
	ctx, cancel := context.WithTimeout(a.collabNativeCtx(), 12*time.Second)
	go func() {
		defer cancel()
		d, err := client.TaskDetail(ctx, project, node, nil)
		a.update(func() {
			if n.gen != gen || n.ws.syncProjID != project || n.ws.preview.client != nil || cs.editor != editor || cs.nodeNote != state {
				return
			}
			if err != nil {
				if collab.IsUnauthorized(err) {
					a.collabNativeRevoked()
					return
				}
				state.err = collab.DescribeError(err)
				return
			}
			cs.restoreCanvasNote(&d)
		})
	}()
}

func (cs *collabCanvasState) restoreCanvasNote(d *collab.ProjectTaskDetail) {
	state := cs.nodeNote
	state.detail = d
	files := d.DescriptionAttachments
	var ids []string
	for _, op := range cs.editor.RawOperations() {
		if op.Type != "node.update" || op.NodeID != d.Task.ID {
			continue
		}
		if op.Mentions != nil {
			state.draftedMentions = true
		}
		if op.AttachmentIDs != nil {
			ids = op.AttachmentIDs
			state.draftedFiles = true
		}
	}
	if state.draftedFiles {
		files = make([]collab.AttachmentView, 0, len(ids))
		for _, id := range ids {
			file, ok := cs.draftFiles[id]
			if !ok {
				for _, saved := range d.DescriptionAttachments {
					if saved.FileID == id {
						file = saved
						break
					}
				}
			}
			if file.FileID == "" {
				state.err = "附件已变更，请刷新节点后再编辑。"
				return
			}
			files = append(files, file)
		}
	}
	cs.nodeUploads.restore("node-description", files)
}

func sameAttachmentIDs(ids []string, files []collab.AttachmentView) bool {
	return slices.EqualFunc(ids, files, func(id string, f collab.AttachmentView) bool { return id == f.FileID })
}

func (cs *collabCanvasState) applyCanvasNote(op *collab.GraphOp) {
	state := cs.nodeNote
	d := state.detail
	ids := collab.ExtractMentions(op.Description, d.Mentionable)
	var saved []string
	for _, m := range d.Mentionable {
		if slices.Contains(d.DescriptionMentions, m.UserName) {
			saved = append(saved, m.UserID)
		}
	}
	if state.draftedMentions || !slices.Equal(ids, saved) {
		op.Mentions = append([]string{}, ids...)
	}
	files := cs.nodeUploads.ids("node-description")
	if state.draftedFiles || !sameAttachmentIDs(files, d.DescriptionAttachments) {
		op.AttachmentIDs = files
		if cs.draftFiles == nil {
			cs.draftFiles = make(map[string]collab.AttachmentView)
		}
		for _, up := range cs.nodeUploads["node-description"] {
			cs.draftFiles[up.attachment.FileID] = *up.attachment
		}
	}
}
