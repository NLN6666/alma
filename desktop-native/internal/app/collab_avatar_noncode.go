//go:build !js

package app

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const avatarMaxNonCodeFileBytes = 10 << 20

type avatarStagedFile struct {
	RelPath  string `json:"relPath"`
	Name     string `json:"name"`
	UploadID string `json:"uploadId"`
	FileID   string `json:"fileId,omitempty"`
	Size     int64  `json:"size"`
}

// stepNonCodeDeliverable drives Files, Link, and Text DeliverableReady tasks with ZERO Git/worktree/PR operations.
// Staged files always use destination="submission" (never "comment") and persist UploadID/FileID durably before calling post_file.
func (r *avatarRunner) stepNonCodeDeliverable(ctx context.Context, call avatarCallFn, i linkIdentity, g avatarGrant,
	policy *deliveryPolicyEnvelope, execDetail *taskExecutionDetailPayload, rec *avatarRunRecord, runPath string, trusted bool) (bool, error) {
	deliv := policy.Deliverable
	switch deliv {
	case "Files":
		if len(rec.StagedFiles) == 0 {
			if len(g.WritablePaths) == 0 {
				return false, errors.New("Files 自动交付需在 WritablePaths 指定待上传的本机文件路径。")
			}
			vUp := evaluateAvatarAuthority(avatarAuthorityInput{
				Grant: g, Policy: policy, Now: r.now(), Action: "upload_files",
				DeviceID: r.DeviceID, WorkspaceTrust: trusted, CurrentHost: g.ProviderEndpointHost, TokenValid: true,
			})
			if !vUp.Allowed {
				return false, fmt.Errorf("未获附件上传授权：%s", strings.Join(vUp.BlockedReasons, ","))
			}
			root := r.primaryDir(g)
			if root == "" {
				return false, errors.New("未配置本地工作目录，无法读取交付文件。")
			}
			for _, rel := range g.WritablePaths {
				norm := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(rel, "\\", "/")))
				if strings.HasPrefix(norm, "../") || strings.HasPrefix(norm, "/") || norm == "." {
					return false, fmt.Errorf("拒绝读取越界路径：%s", rel)
				}
				full := filepath.Join(root, filepath.FromSlash(norm))
				st, err := os.Lstat(full)
				if err != nil {
					return false, fmt.Errorf("无法读取交付文件 %s：%w", norm, err)
				}
				if st.Mode()&os.ModeSymlink != 0 || st.IsDir() || st.Size() <= 0 || st.Size() > avatarMaxNonCodeFileBytes {
					return false, fmt.Errorf("交付文件无效或超出大小限制：%s", norm)
				}
				rec.StagedFiles = append(rec.StagedFiles, avatarStagedFile{
					RelPath:  norm,
					Name:     filepath.Base(norm),
					UploadID: qwPaUUID(),
					Size:     st.Size(),
				})
			}
			if err := saveAvatarRun(runPath, *rec); err != nil {
				return false, err
			}
		}

		// Stage any pending file with its durable UploadID (destination MUST be "submission", never "comment").
		var fileIDs []string
		root := r.primaryDir(g)
		for idx := range rec.StagedFiles {
			sf := &rec.StagedFiles[idx]
			if sf.FileID == "" {
				full := filepath.Join(root, filepath.FromSlash(sf.RelPath))
				data, err := os.ReadFile(full)
				if err != nil {
					return false, err
				}
				rec.PendingOp = &avatarPendingOp{
					OperationID: sf.UploadID,
					OpType:      "post_file.submission",
					BranchName:  sf.Name,
					CreatedAt:   r.now().Format(time.RFC3339),
				}
				if err := saveAvatarRun(runPath, *rec); err != nil {
					return false, err
				}
				var uploaded struct {
					FileID      string `json:"fileId"`
					Name        string `json:"name"`
					Size        int64  `json:"size"`
					Destination string `json:"destination"`
					Attached    bool   `json:"attached"`
				}
				if err := call(ctx, "post_file", map[string]any{
					"projectId":     i.Project,
					"taskId":        i.Task,
					"destination":   "submission",
					"name":          sf.Name,
					"version":       mustInt64(execDetail.TaskVersion),
					"uploadId":      sf.UploadID,
					"contentBase64": base64.StdEncoding.EncodeToString(data),
				}, &uploaded); err != nil {
					return false, err
				}
				if uploaded.Destination != "submission" || uploaded.Attached || uploaded.FileID == "" {
					return false, errors.New("暂存附件回执不符合 submission 隔离要求。")
				}
				sf.FileID = uploaded.FileID
				rec.PendingOp = nil
				_ = saveAvatarRun(runPath, *rec)
				if r.InjectLostReceipt != nil && r.InjectLostReceipt("post_file.submission") {
					return false, errors.New("simulated lost post_file receipt")
				}
			}
			fileIDs = append(fileIDs, sf.FileID)
		}

		// Verify DeliverableReady evidence with owned staged submission file IDs.
		var evResp deliveryEvidenceResponsePayload
		if err := call(ctx, "get_delivery_evidence", map[string]any{
			"projectId":           i.Project,
			"taskId":              i.Task,
			"executionId":         rec.ExecutionID,
			"stagedAttachmentIds": fileIDs,
		}, &evResp); err != nil {
			return false, err
		}
		if evResp.Current == nil || !evResp.Current.Complete {
			if evResp.Current != nil {
				rec.BlockedReason = strings.Join(evResp.Current.BlockedReasons, ",")
			} else {
				rec.BlockedReason = "evidence_unavailable"
			}
			_ = saveAvatarRun(runPath, *rec)
			return false, nil
		}
		note := rec.CandidateNote
		if note == "" {
			note = fmt.Sprintf("Automated Files delivery (%d file(s), exec %s).", len(fileIDs), rec.ExecutionID)
		}
		return r.submitNonCodeExecution(ctx, call, i, g, policy, execDetail, rec, runPath, trusted, &evResp, fileIDs, "", note)

	case "Link":
		link := strings.TrimSpace(rec.CandidateLink)
		if link == "" {
			return false, errors.New("Link 自动交付未提供 HTTPS 链接。")
		}
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return false, errors.New("Link 自动交付仅接受不含用户信息的 HTTPS 链接。")
		}
		var evResp deliveryEvidenceResponsePayload
		if err := call(ctx, "get_delivery_evidence", map[string]any{
			"projectId":     i.Project,
			"taskId":        i.Task,
			"executionId":   rec.ExecutionID,
			"candidateLink": u.String(),
		}, &evResp); err != nil {
			return false, err
		}
		if evResp.Current == nil || !evResp.Current.Complete {
			if evResp.Current != nil {
				rec.BlockedReason = strings.Join(evResp.Current.BlockedReasons, ",")
			}
			_ = saveAvatarRun(runPath, *rec)
			return false, nil
		}
		note := rec.CandidateNote
		if note == "" {
			note = "Automated Link delivery."
		}
		return r.submitNonCodeExecution(ctx, call, i, g, policy, execDetail, rec, runPath, trusted, &evResp, nil, u.String(), note)

	case "Text":
		note := strings.TrimSpace(rec.CandidateNote)
		if note == "" {
			return false, errors.New("Text 自动交付未提供说明正文。")
		}
		var evResp deliveryEvidenceResponsePayload
		if err := call(ctx, "get_delivery_evidence", map[string]any{
			"projectId":     i.Project,
			"taskId":        i.Task,
			"executionId":   rec.ExecutionID,
			"candidateNote": note,
		}, &evResp); err != nil {
			return false, err
		}
		if evResp.Current == nil || !evResp.Current.Complete {
			if evResp.Current != nil {
				rec.BlockedReason = strings.Join(evResp.Current.BlockedReasons, ",")
			}
			_ = saveAvatarRun(runPath, *rec)
			return false, nil
		}
		return r.submitNonCodeExecution(ctx, call, i, g, policy, execDetail, rec, runPath, trusted, &evResp, nil, "", note)
	}
	return false, fmt.Errorf("不支持的非代码交付类型：%s", deliv)
}

func (r *avatarRunner) submitNonCodeExecution(ctx context.Context, call avatarCallFn, i linkIdentity, g avatarGrant,
	policy *deliveryPolicyEnvelope, execDetail *taskExecutionDetailPayload, rec *avatarRunRecord, runPath string, trusted bool,
	evResp *deliveryEvidenceResponsePayload, attachmentIDs []string, link, note string) (bool, error) {
	vSub := evaluateAvatarAuthority(avatarAuthorityInput{
		Grant: g, Policy: policy, Now: r.now(), Action: "submit_review",
		DeviceID: r.DeviceID, WorkspaceTrust: trusted, CurrentHost: g.ProviderEndpointHost, TokenValid: true,
	})
	if !vSub.Allowed {
		rec.BlockedReason = strings.Join(vSub.BlockedReasons, ",")
		_ = saveAvatarRun(runPath, *rec)
		return false, fmt.Errorf("未获自动送审授权：%s", rec.BlockedReason)
	}
	opID := qwPaUUID()
	rec.PendingOp = &avatarPendingOp{
		OperationID: opID, OpType: "task.execution.submit", CreatedAt: r.now().Format(time.RFC3339),
	}
	if err := saveAvatarRun(runPath, *rec); err != nil {
		return false, err
	}
	args := map[string]any{
		"projectId":                 i.Project,
		"taskId":                    i.Task,
		"operationId":               opID,
		"expectedVersion":           mustInt64(execDetail.TaskVersion),
		"expectedPolicyVersion":     mustInt64(policy.Policy.PolicyVersion),
		"expectedAssignmentVersion": mustInt64(policy.Policy.AssignmentVersion),
		"executionId":               rec.ExecutionID,
		"executionCycle":            rec.ExecutionCycle,
		"leaseGeneration":           rec.LeaseGeneration,
		"deviceId":                  r.DeviceID,
		"revisionRound":             rec.RevisionRound,
		"evidenceVersion":           mustInt64(evResp.Current.EvidenceVersion),
		"expectedEvidenceDigest":    evResp.Current.Digest,
		"pullBindingIds":            []string{},
		"note":                      note,
	}
	if len(attachmentIDs) > 0 {
		args["attachmentIds"] = attachmentIDs
	}
	if link != "" {
		args["link"] = link
	}
	var submitted submittedTaskExecutionPayload
	err := call(ctx, "submit_execution", args, &submitted)
	if err != nil {
		return false, err
	}
	if r.InjectLostReceipt != nil && r.InjectLostReceipt("task.execution.submit") {
		return false, errors.New("simulated lost submit receipt")
	}
	rec.SubmissionID = submitted.Receipt.SubmissionID
	rec.ExecutionVersion = mustInt64(submitted.ExecutionVersion)
	rec.PendingOp = nil
	rec.LocalState = "WaitingReview"
	rec.BlockedReason = ""
	rec.LastAction = "submitted"
	return true, saveAvatarRun(runPath, *rec)
}

func isValidNonCodeDeliverable(d string) bool {
	return slices.Contains([]string{"Files", "Link", "Text"}, d)
}
