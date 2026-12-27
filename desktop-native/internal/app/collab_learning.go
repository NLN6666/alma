package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Only these operations cross the site boundary. No client-supplied model
// prompt, derived skill code or verifier output is accepted for promotion.
type learningRequest struct {
	User           string `json:"user"`
	Task           string `json:"task"`
	Version        string `json:"version"`
	Op             string `json:"op"`
	Policy         int    `json:"policy"`
	ID             string `json:"id,omitempty"`
	Revision       int    `json:"revision,omitempty"`
	Parent         string `json:"parent,omitempty"`
	Discussion     string `json:"discussion,omitempty"`
	Shared         bool   `json:"shared,omitempty"`
	Evidence       string `json:"evidence,omitempty"`
	Opinion        string `json:"opinion,omitempty"`
	Claim          string `json:"claim,omitempty"`
	Expect         string `json:"expect,omitempty"`
	Actual         string `json:"actual,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Conditions     string `json:"conditions,omitempty"`
	Counterexample string `json:"counterexample,omitempty"`
	Level          string `json:"level,omitempty"`
	LocalOnly      bool   `json:"localOnly"`
	Method         string `json:"method,omitempty"`
	Grant          string `json:"grant,omitempty"`
}
type learningRecord struct {
	ID, Author, Source, Parent, Discussion, Version                                     string
	Evidence, Opinion, Claim, Agent, Expect, Actual, Reason, Conditions, Counterexample string
	Shared                                                                              bool
}
type learningReview struct {
	ID, Method, Grant                  string
	Revision                           int
	Approved, Consented, Failed, Skill bool
	Adopted, Used                      time.Time
}
type learningPolicy struct {
	Revision  int
	Level     string
	LocalOnly bool
}
type learningSnapshot struct {
	User, Project, Task, Version string
	Owner                        bool
	Policy                       learningPolicy
	Records                      []learningRecord
	Reviews                      []learningReview
	Receipts                     []struct {
		ID, Discussion        string
		Published, Authorized time.Time
	}
}

var errLearning = errors.New("未能核实项目权限或记录版本。已清除当前索引，请重新读取，不要重复提交。")

func learningEnabled() bool { return !webBuild && os.Getenv("ALMA_DISABLE_COLLAB_LEARNING") != "1" }
func learningPost(ctx context.Context, panel string, i linkIdentity, q learningRequest) (learningSnapshot, error) {
	q.User, q.Task, q.Version = i.User, i.Task, i.Version
	v, err := panelPost(ctx, panel, i, "learning", q, decodeLearningPages)
	if err != nil || !v.matches(i) {
		return learningSnapshot{}, errLearning
	}
	return v, nil
}

// Keep one decoder so read-ahead never loses a page. Only expose the view
// after the complete array arrives, including the closing delimiter.
func decodeLearningPages(body io.Reader, dst *learningSnapshot) error {
	const limit = 4 << 20
	reader := &io.LimitedReader{R: body, N: limit}
	d := json.NewDecoder(reader)
	first, err := d.Token()
	if err != nil || first != json.Delim('[') || !d.More() {
		return errLearning
	}
	var view learningSnapshot
	for page := 0; d.More(); page++ {
		start := d.InputOffset()
		reader.N = limit
		var v learningSnapshot
		if d.Decode(&v) != nil || d.InputOffset()-start > limit {
			return errLearning
		}
		if page == 0 {
			view = v
		} else {
			if v.User != view.User || v.Task != view.Task || v.Project != view.Project || v.Version != view.Version || v.Policy != view.Policy || v.Owner != view.Owner {
				return errLearning
			}
			view.Records = append(view.Records, v.Records...)
			view.Reviews = append(view.Reviews, v.Reviews...)
			view.Receipts = append(view.Receipts, v.Receipts...)
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim(']') {
		return errLearning
	}
	*dst = view
	return nil
}
func (v learningSnapshot) matches(i linkIdentity) bool {
	return v.User == i.User && v.Project == i.Project && v.Task == i.Task && v.Version == i.Version && v.Policy.Level != ""
}

// A personal entry is reconstructed from a fresh grant, never hydrated from a
// local backup. Its text is from this closed catalogue, not the source record.
type learnedMethod struct{ Method, Limit, Proof, Skill string }

func (m learnedMethod) context() string {
	return m.Method + "\n适用限制：" + m.Limit + "\n独立验证：" + m.Proof + "\n" + m.Skill
}

var learningGoals = map[string]string{"roots": "按原始来源去重", "union": "用并集保留互补结果", "intersection": "用交集保留互补结果"}

func independentMethod(kind string, skill bool) (learnedMethod, bool) {
	var m learnedMethod
	switch kind {
	case "roots":
		sources := map[int]bool{}
		for _, id := range []int{7, 7, 7, 9, 11} {
			sources[id] = true
		}
		if len(sources) != 3 {
			return m, false
		}
		m = learnedMethod{"统计独立证据时按原始来源计数，不按引用次数计数。", "需要可靠的原始来源标识；不同标识不保证相互独立。", "合成的五条引用指向三个来源，重复引用没有增加计数。", "列出原始来源，合并同源转述，再检查各来源是否独立。"}
	case "union", "intersection":
		sets := []string{"AB", "BC"}
		seen := map[rune]int{}
		for _, s := range sets {
			for _, id := range s {
				seen[id]++
			}
		}
		for _, id := range "ABC" {
			if seen[id] == 0 || kind == "intersection" && seen[id] != len(sets) {
				return m, false
			}
		}
		m = learnedMethod{"比较两组检索结果时，分别统计独有命中、重叠命中和合并覆盖率。", "只验证覆盖，不保证准确率或排序质量。", "合成集合 AB 与 BC 合并覆盖 ABC，单组均漏一项。", "先按稳定标识去重，再计算双方独有命中和并集覆盖，另查误报。"}
	default:
		return m, false
	}
	if !skill {
		m.Skill = ""
	}
	return m, true
}

type learningHit struct {
	record         learningRecord
	summary, skill string
}
type learningIndex struct {
	hits     []learningHit
	sources  int
	personal map[string]learnedMethod
	reviews  map[string]learningReview
}

// Built off the UI thread only after task and account authorization. The
// derived text and the search index have the lifetime of the authorized view.
func learningBuild(i linkIdentity, v learningSnapshot, query string) learningIndex {
	var out learningIndex
	if !v.matches(i) {
		return out
	}
	sources := map[string]bool{}
	mine := map[string]bool{}
	query = strings.ToLower(strings.TrimSpace(query))
	out.reviews = map[string]learningReview{}
	for _, r := range v.Records {
		if r.Author != i.User && !r.Shared {
			continue
		}
		if r.Author == i.User {
			mine[r.ID] = true
		}
		summary := fmt.Sprintf("判断：%s\n预期：%s · 实际：%s\n修订：%s", r.Claim, r.Expect, r.Actual, r.Reason)
		skill := ""
		if r.Conditions != "" && r.Actual != "" && r.Reason != "" {
			skill = fmt.Sprintf("当%s，先验证%s，再根据%s修订。反例：%s", r.Conditions, r.Expect, r.Actual, r.Counterexample)
		}
		if query != "" && !strings.Contains(strings.ToLower(strings.Join([]string{summary, skill, r.Evidence, r.Agent, r.Opinion, r.Conditions, r.Counterexample}, "\n")), query) {
			continue
		}
		sources[r.Source] = true
		out.hits = append(out.hits, learningHit{r, summary, skill})
	}
	out.sources = len(sources)
	blocked := v.Policy.Level == "secret" || os.Getenv("ALMA_DISABLE_LEARNING_RETURN") == "1"
	for _, r := range v.Reviews {
		if !mine[r.ID] && !v.Owner {
			continue
		}
		out.reviews[r.ID] = r
		if blocked {
			continue
		}
		if !mine[r.ID] || !r.Approved || !r.Consented || r.Failed || r.Adopted.IsZero() || !validLinkID.MatchString(r.Grant) || r.Grant == swarmZero {
			continue
		}
		if m, ok := independentMethod(r.Method, r.Skill); ok {
			if out.personal == nil {
				out.personal = map[string]learnedMethod{}
			}
			out.personal[r.Grant] = m
		}
	}
	return out
}

type learningRoom struct {
	view                          learningSnapshot
	index                         learningIndex
	form                          learningRequest
	query, notice, confirm, model string
	timer                         *time.Timer
	busy                          bool
}

func (r *learningRoom) stop() {
	if r.timer != nil {
		r.timer.Stop()
	}
	r.view = learningSnapshot{}
	r.index = learningIndex{}
	r.confirm = ""
	r.form = learningRequest{}
	r.query = ""
}
func (a *App) openLearning(f *linkFlow, discussion string) {
	if f.swarm != nil {
		f.swarm.stop()
		f.swarm = nil
	}
	f.learning = &learningRoom{form: learningRequest{Discussion: discussion}}
	a.learn(f, learningRequest{Op: "read"})
}
func (a *App) learn(f *linkFlow, q learningRequest) {
	r := f.learning
	if r == nil || r.busy || !a.linkActive(f) || !learningEnabled() {
		return
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	r.busy = true
	r.notice = ""
	r.confirm = ""
	ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
	f.cancel = cancel
	panel, i, query, client, model := a.collab.panel, f.target, r.query, a.client, r.model
	q.Policy = r.view.Policy.Revision
	localOnly := r.view.Policy.LocalOnly
	go func() {
		defer cancel()
		var err error
		if q.Op == "use" {
			if client == nil {
				err = errLearning
			} else {
				main, e := client.PersonalOverview(ctx)
				if e != nil || main == nil || main.ThreadID == nil || *main.ThreadID != f.current {
					err = errLearning
				} else if localOnly && !client.CollabLocalModelsOnly(ctx) {
					err = errors.New("项目要求仅使用本机模型，未发送。")
				}
			}
		}
		var v learningSnapshot
		if err == nil {
			v, err = learningPost(ctx, panel, i, q)
		}
		index := learningBuild(i, v, query)
		a.update(func() {
			if f.learning != r || !a.linkActive(f) {
				return
			}
			r.busy = false
			if err != nil || !learningEnabled() {
				r.stop()
				r.notice = errLearning.Error()
				if err != nil {
					r.notice = err.Error()
				}
				return
			}
			r.view = v
			r.index = index
			if q.Op == "record" {
				r.form = learningRequest{}
			}
			if q.Op == "use" {
				m, ok := index.personal[q.Grant]
				review := index.reviews[q.ID]
				if !ok || review.Grant != q.Grant || review.Used.IsZero() || !a.tdPersonal() || a.pickModelFor(f.current) != model || model == "" || a.socket == nil || a.socket.Session() == 0 || a.generating[f.current] || os.Getenv("ALMA_DISABLE_LEARNING_RETURN") == "1" {
					r.stop()
					r.notice = "接收方或授权已改变，未发送。"
					return
				}
				a.collab.dropFlow()
				a.collab.hide()
				a.sendTurn(f.current, "请解释本次授权的通用方法及其适用限制。", model, true, m.context())
				return
			}
			r.timer = time.AfterFunc(15*time.Second, func() {
				a.update(func() {
					if f.learning == r && a.linkActive(f) && !r.busy {
						a.learn(f, learningRequest{Op: "read"})
					}
				})
			})
		})
	}()
}
