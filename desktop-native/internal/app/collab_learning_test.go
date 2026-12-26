package app

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

func TestCollabLearningLargePages(t *testing.T) {
	i, first := learningFixture(t)
	last := first
	first.Records = make([]learningRecord, 48)
	for j := range first.Records {
		first.Records[j] = learningRecord{Author: i.User, Evidence: strings.Repeat("原始证据", 300)}
	}
	pages := make([]learningSnapshot, 26)
	for j := range pages {
		pages[j] = first
	}
	pages[len(pages)-1] = last
	data, err := json.Marshal(pages)
	if err != nil || len(data) <= 4<<20 {
		t.Fatal("fixture must cross the old whole-response limit", err)
	}
	var got learningSnapshot
	if err = decodeLearningPages(bytes.NewReader(data), &got); err != nil {
		t.Fatal(err)
	}
	index := learningBuild(i, got, "A-MARK")
	if len(index.hits) != 1 || index.reviews[index.hits[0].record.ID].Grant != last.Reviews[0].Grant {
		t.Fatal("last page missing the review needed for withdrawal")
	}
	last.Project = qwPaUUID()
	mixed, _ := json.Marshal([]learningSnapshot{first, last})
	for _, bad := range [][]byte{mixed, data[:len(data)-1], []byte("[]")} {
		var partial learningSnapshot
		if decodeLearningPages(bytes.NewReader(bad), &partial) == nil || len(partial.Records) > 0 {
			t.Fatal("partial or mixed scope snapshot accepted")
		}
	}
}

func learningFixture(t *testing.T) (linkIdentity, learningSnapshot) {
	t.Helper()
	t.Setenv("ALMA_DISABLE_LEARNING_RETURN", "")
	t.Setenv("ALMA_DISABLE_COLLAB_LEARNING", "")
	i := linkIdentity{User: qwPaUUID(), Project: qwPaUUID(), Task: qwPaUUID(), Version: "9007199254740993"}
	row := learningRecord{ID: qwPaUUID(), Author: i.User, Source: qwPaUUID(), Parent: swarmZero, Discussion: swarmZero, Version: i.Version, Evidence: "A-MARK", Claim: "A-MARK claim", Agent: "A-MARK suggestion", Opinion: "my opinion", Expect: "A-MARK expected", Actual: "A-MARK actual", Reason: "A-MARK reason", Conditions: "A-MARK condition"}
	review := learningReview{ID: row.ID, Revision: 5, Method: "roots", Approved: true, Consented: true, Adopted: time.Now(), Grant: qwPaUUID(), Skill: true}
	v := learningSnapshot{User: i.User, Project: i.Project, Task: i.Task, Version: i.Version, Policy: learningPolicy{1, "restricted", true}, Records: []learningRecord{row}, Reviews: []learningReview{review}}
	return i, v
}
func TestCollabLearningPartitions(t *testing.T) {
	i, v := learningFixture(t)
	other, b := learningFixture(t)
	other.User = i.User
	b.User = i.User
	b.Records[0] = learningRecord{ID: qwPaUUID(), Author: i.User, Source: qwPaUUID(), Evidence: "B-MARK", Claim: "B-MARK claim", Actual: "B-MARK actual", Conditions: "B-MARK scope", Reason: "changed"}
	for range 3 {
		x := v.Records[len(v.Records)-1]
		x.Parent = x.ID
		x.ID = qwPaUUID()
		v.Records = append(v.Records, x)
	}
	hidden := v.Records[0]
	hidden.Author = qwPaUUID()
	hidden.ID = qwPaUUID()
	hidden.Evidence = "PRIVATE-OTHER"
	v.Records = append(v.Records, hidden)
	a := learningBuild(i, v, "A-MARK")
	if a.sources != 1 || len(a.hits) != 4 || !strings.Contains(a.hits[0].summary, "A-MARK") || !strings.Contains(a.hits[0].skill, "A-MARK") {
		t.Fatal("wrong provenance or missing derived entry")
	}
	if len(learningBuild(i, v, "PRIVATE-OTHER").hits) > 0 || len(learningBuild(other, v, "").hits) > 0 || len(learningBuild(other, b, "A-MARK").hits) > 0 || len(learningBuild(i, v, "B-MARK").hits) > 0 {
		t.Fatal("cross-partition result")
	}
	bh := learningBuild(other, b, "B-MARK")
	if len(bh.hits) != 1 || !strings.Contains(bh.hits[0].skill, "B-MARK") {
		t.Fatal("second project missing")
	}
	method := a.personal[v.Reviews[0].Grant]
	if method.Skill == "" || method.Proof == "" || method.Limit == "" {
		t.Fatal("verified experience missing")
	}
	raw, _ := json.Marshal(a.personal)
	for _, secret := range []string{"A-MARK", "B-MARK", i.User, i.Project, i.Task, v.Records[0].ID, v.Records[0].Source, "my opinion"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("unreviewed source escaped")
		}
	}
}
func TestCollabLearningReturnGates(t *testing.T) {
	i, v := learningFixture(t)
	for _, tc := range []struct {
		name, level, goal   string
		project, user, want bool
	}{
		{"secret", "secret", "roots", true, true, false}, {"project only", "restricted", "roots", true, false, false}, {"user only", "internal", "roots", false, true, false}, {"counterexample", "public", "intersection", true, true, false}, {"verified", "internal", "union", true, true, true}, {"free text", "public", "project-marker", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := v
			r := v.Reviews[0]
			r.Approved = tc.project
			r.Consented = tc.user
			r.Method = tc.goal
			snapshot.Policy.Level = tc.level
			snapshot.Reviews = []learningReview{r}
			result := learningBuild(i, snapshot, "")
			if (len(result.personal) > 0) != tc.want {
				t.Fatal("wrong gate outcome")
			}
		})
	}
	t.Setenv("ALMA_DISABLE_LEARNING_RETURN", "1")
	if len(learningBuild(i, v, "").personal) > 0 {
		t.Fatal("disabled return")
	}
}
func TestCollabLearningRestore(t *testing.T) {
	i, v := learningFixture(t)
	r := &learningRoom{view: v, index: learningBuild(i, v, ""), query: "A-MARK", form: learningRequest{Opinion: "A-MARK"}}
	// Only durable personal data is eligible for backup, not authority to query the project.
	raw, _ := json.Marshal(r.index.personal)
	file := filepath.Join(t.TempDir(), "experience.json")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	r.stop()
	if r.query != "" || r.form.Opinion != "" || len(r.index.reviews) > 0 || len(r.index.hits) > 0 || len(r.index.personal) > 0 {
		t.Fatal("stale project data")
	}
	backup, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var old map[string]learnedMethod
	if json.Unmarshal(backup, &old) != nil || len(old) != 1 {
		t.Fatal("invalid backup control")
	}
	v.Records = nil
	v.Reviews = nil
	for _, snapshot := range []learningSnapshot{{}, v} {
		r.index = learningBuild(i, snapshot, "")
		for grant := range old {
			if _, ok := r.index.personal[grant]; ok {
				t.Fatal("restored grant")
			}
		}
	}
}
func TestCollabLearningNative(t *testing.T) {
	i, v := learningFixture(t)
	a, _ := liveApp()
	f := &linkFlow{target: i, learning: &learningRoom{view: v, index: learningBuild(i, v, "")}}
	tt := ui.NewTester(func(c *ui.Context) {
		if f.learning != nil {
			a.learningView(c, theme.Light(), f)
		}
	}, 1100, 1800)
	tt.Frame()
	tt.Frame()
	if err := tt.Click("撤回原证据"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("确认：撤回原证据"); !ok || f.learning.busy {
		t.Fatal("withdrawal should require confirmation", tt.Texts())
	}
	if err := tt.Click("取消操作"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if f.learning.confirm != "" || len(f.learning.index.personal) != 1 {
		t.Fatal("cancellation removed live experience")
	}
}
func TestCollabLearningLocalModelRestriction(t *testing.T) {
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	p := swarmPolicy{Endpoint: "https://example.invalid/v1/chat/completions"}
	if p.permitted(true) || !p.permitted(false) {
		t.Fatal("project gate")
	}
	p.Endpoint = "http://127.0.0.1:8042/v1/chat/completions"
	if !p.permitted(true) {
		t.Fatal("loopback blocked")
	}
}
