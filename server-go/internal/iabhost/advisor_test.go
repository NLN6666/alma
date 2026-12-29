package iabhost

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/ai/provider"
)

type reviewScript struct {
	provider.LanguageModel
	project  string
	negative bool
	foreign  bool
	steps    []string
}

func (s *reviewScript) Provider() string                                          { return "alma.local" }
func (s *reviewScript) ModelID() string                                           { return "offline-script" }
func (s *reviewScript) SupportedURLs(context.Context) map[string][]*regexp.Regexp { return nil }
func (s *reviewScript) DoGenerate(_ context.Context, o provider.CallOptions) (*provider.GenerateResult, error) {
	raw, _ := json.Marshal(o.Prompt)
	other := "A_ONLY"
	if s.project == "A" {
		other = "B_ONLY"
	}
	if len(o.Prompt) != 1 || len(s.steps) == 0 || regexp.MustCompile("merge_pr|child-|hidden-history|ticket|Bash|"+other).Match(raw) {
		return nil, fmt.Errorf("model input isolation")
	}
	action := s.steps[0]
	if !s.negative {
		if len(o.Tools) != len(s.steps)-1 {
			return nil, fmt.Errorf("wrong schema count")
		}
		for i, tool := range o.Tools {
			if tool.Name != s.steps[i] {
				return nil, fmt.Errorf("unexpected activation")
			}
		}
	}
	s.steps = s.steps[1:]
	if action != "finish" && action != "concern" {
		args := "{}"
		if s.foreign {
			args = `{"project":"B"}`
		}
		return &provider.GenerateResult{Content: []provider.Content{{Type: "tool-call", ToolName: action, ToolCallID: "1", Input: args}}, FinishReason: provider.FinishReason{Unified: "tool-calls"}}, nil
	}
	return &provider.GenerateResult{Content: []provider.Content{{Type: "text", Text: action}}, FinishReason: provider.FinishReason{Unified: "stop"}}, nil
}
func TestAdvisorDesktop(t *testing.T) {
	if os.Getenv("G2_DESKTOP") != "1" {
		t.Skip("desktop fixture required")
	}
	r := newRig(t, nil, false)
	cmd := exec.CommandContext(t.Context(), "./g2-host.test.exe", "-test.run=^TestAdvisorSocket$", "-test.v")
	cmd.Dir = "../../.."
	cmd.Env = append(os.Environ(), "G3_PORT="+strings.TrimPrefix(r.srv.URL, "http://127.0.0.1:"))
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stdout)
	ids := map[string]string{}
	for scanner.Scan() {
		if line, ok := strings.CutPrefix(scanner.Text(), "tickets "); ok {
			if json.Unmarshal([]byte(line), &ids) != nil {
				t.Fatal("tickets")
			}
			break
		}
	}
	if len(ids) != 13 {
		t.Fatal("missing handshake")
	}
	eventually(t, r.hub.Connected)
	defer func() {
		r.dial(HostPath, false).CloseNow()
		for scanner.Scan() {
			t.Log(scanner.Text())
		}
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	run := func(id string, actions ...string) (ReviewReport, error) {
		project := "A"
		if id == "B" {
			project = "B"
		}
		return r.hub.ReviewEvidence(t.Context(), ids[id], &reviewScript{project: project, steps: actions, negative: id != "A" && id != "B" && id != "snapshot" && id != "empty", foreign: id == "foreign"})
	}
	if out, e := run("snapshot", "finish"); e != nil || len(out.Locations) != 3 {
		t.Fatal(out, e)
	}
	if out, e := run("empty", "finish"); e != nil || out.Conclusion != "inconclusive" {
		t.Fatal(out, e)
	}
	for _, id := range []string{"revoked", "changed"} {
		if out, e := run(id, "finish"); e == nil || e.Error() != "STALE_CONTEXT" || out.Conclusion != "" {
			t.Fatal(id, e)
		}
	}
	if _, e := run("sibling", "merge_pr"); e == nil || e.Error() != "SCOPE_DENIED" {
		t.Fatal(e)
	}
	for _, id := range []string{"Bash", "script", "proxy", "delegate", "http", "foreign"} {
		action := id
		if id == "foreign" {
			action = "ci"
		}
		if _, e := run(id, action); e == nil || e.Error() != "SCOPE_DENIED" {
			t.Fatal(id, e)
		}
	}
	done := make(chan bool, 2)
	for _, id := range []string{"A", "B"} {
		go func() {
			report, e := run(id, "code", "diff", "ci", "concern")
			ok := e == nil && report.Conclusion == "concern" && len(report.Locations) == 3
			for _, loc := range report.Locations {
				ok = ok && strings.HasPrefix(loc, id+"/repo/pr/128@h1")
			}
			done <- ok
		}()
	}
	for range 2 {
		if !<-done {
			t.Error("concurrent report")
		}
	}
}
