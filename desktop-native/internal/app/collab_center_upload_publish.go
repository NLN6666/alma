package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/yetone/alma/desktop-native/internal/collab"
)

var (
	errCenterUploadDenied = errors.New("task publication is not permitted")
	errCenterUploadStale  = errors.New("approved task changed")
	errCenterUploadRetry  = errors.New("task publication receipt is unconfirmed")
)

type centerUploadTarget struct {
	project, task, title string
	version              collab.Int64
	limited              bool
}

type centerUploadAsset struct {
	name, key, digest, id string
	data                  []byte
}

// Once approved, the target, payload and idempotency keys cannot be edited.
// A lost upload receipt replays that upload; a lost comment receipt replays
// the same atomic publication. Staged files alone are not visible as references.
type centerUploadPlan struct {
	target         centerUploadTarget
	body, key      string
	assets         []centerUploadAsset
	checkScope     func(context.Context) error
	commentStarted bool
	published      bool
}

type centerTaskUploadClient interface {
	TaskDetail(context.Context, string, string, *collab.Int64) (collab.ProjectTaskDetail, error)
	UploadAttachment(context.Context, string, string, *collab.Int64, string, string, []byte) (collab.AttachmentView, error)
	ExecuteCommand(context.Context, string, string, any, string, any) error
}

func centerCanUpload(detail collab.ProjectTaskDetail, project, task string) bool {
	return detail.ProjectID == project && detail.Task.ID == task && detail.Task.ArchivedAt == nil &&
		detail.Capabilities.CanComment && detail.Capabilities.CanAttachCommentFiles
}

func centerBuildUploadPlan(ctx context.Context, target centerUploadTarget, body string, groups []centerLocalGroup) (*centerUploadPlan, error) {
	if len(groups) == 0 || len(groups) > centerUploadAttachments || !validLinkID.MatchString(target.project) ||
		!validLinkID.MatchString(target.task) || body == "" {
		return nil, errCenterUploadDenied
	}
	plan := &centerUploadPlan{target: target, body: body, key: collab.NewUUID(), assets: make([]centerUploadAsset, 0, len(groups))}
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var data []byte
		if g.folder {
			var err error
			data, err = centerPackUpload(ctx, g.files)
			if err != nil {
				return nil, err
			}
		} else {
			data = g.files[0].data
		}
		if len(data) == 0 {
			return nil, errCenterUploadDenied
		}
		digest := sha256.Sum256(data)
		plan.assets = append(plan.assets, centerUploadAsset{name: g.name, key: collab.NewUUID(), data: data, digest: hex.EncodeToString(digest[:])})
	}
	return plan, nil
}

type centerUploadComment struct {
	ProjectID       string       `json:"projectId"`
	NodeID          string       `json:"nodeId"`
	ExpectedVersion collab.Int64 `json:"expectedVersion"`
	Body            string       `json:"body"`
	AttachmentIDs   []string     `json:"attachmentIds"`
}

func centerUploadError(err error) error {
	var api *collab.APIError
	if errors.As(err, &api) {
		if api.Code == "VERSION_CONFLICT" {
			return errCenterUploadStale
		}
		if api.Status >= http.StatusBadRequest && api.Status < http.StatusInternalServerError &&
			api.Status != http.StatusRequestTimeout && api.Status != http.StatusTooManyRequests && api.Status != http.StatusConflict {
			return errCenterUploadDenied
		}
	}
	return errCenterUploadRetry
}

func (plan *centerUploadPlan) confirm(ctx context.Context, client centerTaskUploadClient) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	project, task := plan.target.project, plan.target.task
	detail, err := client.TaskDetail(ctx, project, task, nil)
	if err != nil {
		return centerUploadError(err)
	}
	// Recover a lost receipt even if an unrelated edit changed the task since
	// publication. Require one of our own comments containing this exact batch.
	if plan.commentStarted && detail.ProjectID == project && detail.Task.ID == task {
		for _, comment := range detail.Comments {
			if !comment.Mine || comment.Body != plan.body || len(comment.Attachments) != len(plan.assets) {
				continue
			}
			found := true
			for _, asset := range plan.assets {
				present := false
				for _, att := range comment.Attachments {
					if att.FileID == asset.id && att.Name == asset.name && att.Size == len(asset.data) {
						present = true
						break
					}
				}
				found = found && present
			}
			if found {
				plan.published = true
				return nil
			}
		}
	}
	if !centerCanUpload(detail, project, task) {
		return errCenterUploadDenied
	}
	if !plan.commentStarted && (detail.Task.Version != plan.target.version || detail.Task.AccessLimited != plan.target.limited) {
		return errCenterUploadStale
	}
	return nil
}

func (plan *centerUploadPlan) publish(ctx context.Context, client centerTaskUploadClient) ([]centerRef, error) {
	if err := plan.confirm(ctx, client); err != nil {
		return nil, err
	}
	if plan.checkScope != nil {
		if err := plan.checkScope(ctx); err != nil {
			return nil, err
		}
	}
	if !plan.published {
		ids := make([]string, 0, len(plan.assets))
		seen := make(map[string]bool, len(plan.assets))
		for i := range plan.assets {
			asset := &plan.assets[i]
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if asset.id == "" {
				att, err := client.UploadAttachment(ctx, plan.target.project, plan.target.task, nil, asset.key, asset.name, asset.data)
				if err != nil {
					return nil, centerUploadError(err)
				}
				if !validLinkID.MatchString(att.FileID) || att.Name != asset.name || att.Size != len(asset.data) {
					return nil, errCenterUploadRetry
				}
				asset.id = att.FileID
			}
			if seen[asset.id] {
				return nil, errCenterUploadRetry
			}
			seen[asset.id] = true
			ids = append(ids, asset.id)
		}
		if !plan.commentStarted {
			// Task metadata, visibility or permissions may have changed during staging.
			if err := plan.confirm(ctx, client); err != nil {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if plan.checkScope != nil {
			if err := plan.checkScope(ctx); err != nil {
				return nil, err
			}
		}
		payload := centerUploadComment{ProjectID: plan.target.project, NodeID: plan.target.task, ExpectedVersion: plan.target.version, Body: plan.body, AttachmentIDs: ids}
		var receipt collab.CommandReceipt
		writeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		plan.commentStarted = true
		err := client.ExecuteCommand(writeCtx, "task.comment.add", plan.key, payload, "", &receipt)
		cancel()
		if err != nil {
			return nil, centerUploadError(err)
		}
		var result struct {
			NodeID    string `json:"nodeId"`
			CommentID string `json:"commentId"`
		}
		if !receipt.OK || !validLinkID.MatchString(receipt.CommandID) ||
			json.Unmarshal(receipt.Result, &result) != nil || result.NodeID != plan.target.task || !validLinkID.MatchString(result.CommentID) {
			return nil, errCenterUploadRetry
		}
		plan.published = true
	}
	refs := make([]centerRef, 0, len(plan.assets))
	for _, asset := range plan.assets {
		refs = append(refs, centerRef{Kind: "file", Project: plan.target.project, ID: asset.id, Version: asset.digest, Title: asset.name})
	}
	return refs, nil
}
