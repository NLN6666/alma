package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
)

// Credentials live outside workspace settings and never cross the WebView or model boundary.
type workAgent struct{ Panel, Project, User, Token string }

var errWorkAgent = errors.New("只读 MCP 身份、项目范围或任务版本未通过核验。请重新授权。")

func workAgentFor(panel string, i linkIdentity) (workAgent, error) {
	return panelAgentFor(os.Getenv("ALMA_COLLAB_MCP_FILE"), panel, i)
}

func panelAgentFor(path, panel string, i linkIdentity) (workAgent, error) {
	var rows []workAgent
	raw, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(raw, &rows) != nil {
		return workAgent{}, errWorkAgent
	}
	for _, r := range rows {
		if r.Panel == panel && r.Project == i.Project && r.User == i.User && strings.HasPrefix(r.Token, "cpat_") {
			return r, nil
		}
	}
	return workAgent{}, errWorkAgent
}

type panelRefusal string

func (e panelRefusal) Error() string { return "协作服务拒绝了操作：" + string(e) }

func (ag workAgent) call(ctx context.Context, name string, args any, out any) error {
	client := http.Client{
		Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: x3CustomTLS()},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	req, err := http.NewRequestWithContext(ctx, "POST", ag.Panel+"mcp", bytes.NewReader(data))
	if err != nil {
		return errWorkAgent
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+ag.Token)
	resp, err := client.Do(req)
	if err != nil {
		return errWorkAgent
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errWorkAgent
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return errWorkAgent
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		for _, line := range bytes.Split(raw, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("data:")) {
				raw = bytes.TrimSpace(line[5:])
				break
			}
		}
	}
	var reply struct {
		ID     int
		Result struct {
			IsError bool
			Content []struct{ Type, Text string }
		}
	}
	if json.Unmarshal(raw, &reply) != nil || reply.ID != 1 || len(reply.Result.Content) != 1 || reply.Result.Content[0].Type != "text" {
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
	if json.Unmarshal([]byte(text), out) != nil {
		return errWorkAgent
	}
	return nil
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
