package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// Credentials live outside workspace settings and never cross the WebView or model boundary.
type workAgent struct {
	Panel, Project, User, Token   string
	credentialFile, credentialEnv string
	hostGrant                     func(workAgent, string, any) bool
}

var errWorkAgent = errors.New("只读 MCP 身份、项目范围或任务版本未通过核验。请重新授权。")

func workAgentFor(panel string, i linkIdentity) (workAgent, error) {
	return panelAgentFromEnv("ALMA_COLLAB_MCP_FILE", panel, i)
}

func panelAgentFromEnv(key, panel string, i linkIdentity) (workAgent, error) {
	ag, err := panelAgentFor(os.Getenv(key), panel, i)
	ag.credentialEnv = key
	return ag, err
}

func panelAgentFor(path, panel string, i linkIdentity) (workAgent, error) {
	var rows []workAgent
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &rows) != nil {
		return workAgent{}, errWorkAgent
	}
	for _, r := range rows {
		if r.Panel == panel && r.Project == i.Project && r.User == i.User && strings.HasPrefix(r.Token, "cpat_") {
			r.credentialFile = path
			return r, nil
		}
	}
	return workAgent{}, errWorkAgent
}

type panelRefusal string

func (e panelRefusal) Error() string { return "协作服务拒绝了操作：" + string(e) }

// A changed token requires a fresh scope check. Never silently upgrade an
// already checked identity to the replacement credentials.
func (ag workAgent) currentToken(name string, args any) (string, error) {
	if ag.credentialFile == "" {
		// Host-issued, request-scoped credentials are owned by the caller.
		if ag.Token == "" || ag.hostGrant == nil || !ag.hostGrant(ag, name, args) {
			return "", errWorkAgent
		}
		return ag.Token, nil
	}
	if ag.credentialEnv != "" && os.Getenv(ag.credentialEnv) != ag.credentialFile {
		return "", errWorkAgent
	}
	fresh, err := panelAgentFor(ag.credentialFile, ag.Panel, linkIdentity{User: ag.User, Project: ag.Project})
	if err != nil || fresh.Token != ag.Token {
		return "", errWorkAgent
	}
	return fresh.Token, nil
}

var panelRequestID atomic.Uint64

func (ag workAgent) call(ctx context.Context, name string, args any, out any) error {
	if ag.Panel == "" || collabBase(ag.Panel) != ag.Panel {
		return errWorkAgent
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	id := panelRequestID.Add(1)
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		return errWorkAgent
	}
	req, err := http.NewRequestWithContext(ctx, "POST", ag.Panel+"mcp", bytes.NewReader(data))
	if err != nil {
		return errWorkAgent
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.GetBody = nil // no transparent replay, including writes with a lost receipt
	client, err := panelClients.client(req.URL)
	if err != nil {
		return errWorkAgent
	}
	token, err := ag.currentToken(name, args)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return panelCallFailure(ctx)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errWorkAgent
	}
	reply, err := readPanelResponse(resp, id)
	if err != nil {
		return panelCallFailure(ctx)
	}
	if _, err := ag.currentToken(name, args); err != nil || ctx.Err() != nil {
		return panelCallFailure(ctx)
	}
	if len(reply.Result.Content) != 1 || reply.Result.Content[0].Type != "text" {
		return errWorkAgent
	}
	text := reply.Result.Content[0].Text
	if reply.Result.IsError {
		code, _, _ := strings.Cut(text, ":")
		if len(code) > 64 || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789") != "" {
			return errWorkAgent
		}
		return panelRefusal(code)
	}
	switch name {
	case "start_task", "comment_task", "set_checklist_item", "submit_task":
		// A successful JSON-RPC envelope is not a business receipt.
		var receipt map[string]json.RawMessage
		if strings.TrimSpace(text) != "true" {
			if json.Unmarshal([]byte(text), &receipt) != nil {
				return errWorkAgent
			}
			switch string(receipt["ok"]) {
			case "false":
				return panelRefusal("OPERATION_FAILED")
			case "true":
				if e := receipt["error"]; e != nil && string(e) != "null" {
					return errWorkAgent
				}
			default:
				return errWorkAgent
			}
		}
	}
	if json.Unmarshal([]byte(text), out) != nil {
		return errWorkAgent
	}
	return nil
}

func panelCallFailure(ctx context.Context) error {
	if ctx.Err() != nil {
		return errors.Join(errWorkAgent, ctx.Err())
	}
	return errWorkAgent
}

func (ag workAgent) check(ctx context.Context, i linkIdentity) error {
	if ag.User != i.User || ag.Project != i.Project || collabBase(ag.Panel) != ag.Panel {
		return errWorkAgent
	}
	call := func(name string, args map[string]string, out any) error { return ag.call(ctx, name, args, out) }
	var me struct {
		UserID string
		Token  struct{ Scopes, ProjectIDs []string }
	}
	if call("whoami", map[string]string{}, &me) != nil || me.UserID != i.User || len(me.Token.Scopes) != 1 || me.Token.Scopes[0] != "panel:read" || len(me.Token.ProjectIDs) != 1 || me.Token.ProjectIDs[0] != i.Project {
		return errWorkAgent
	}
	var project struct {
		ProjectID string
		Tasks     []struct{ TaskID string }
	}
	if call("get_project", map[string]string{"projectId": i.Project}, &project) != nil || project.ProjectID != i.Project {
		return errWorkAgent
	}
	for _, task := range project.Tasks {
		if task.TaskID != i.Task {
			continue
		}
		var d struct {
			ProjectID, TaskID string
			Version           json.Number
		}
		if call("get_task", map[string]string{"projectId": i.Project, "taskId": i.Task}, &d) == nil && d.TaskID == i.Task && d.ProjectID == i.Project && d.Version.String() == i.Version {
			return nil
		}
	}
	return errWorkAgent
}
