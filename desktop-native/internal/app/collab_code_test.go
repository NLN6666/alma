package app

import (
	"strings"
	"testing"
)

func TestCollabReviewBoundary(t *testing.T) {
	const site = "https://git.test/team/"
	const repo = site + "dev/code/"
	files := &codeReview{target: "pulls/42/files"}
	actions := &codeReview{target: "actions"}
	for _, tc := range []struct {
		url                      string
		files, actions, download bool
	}{
		{repo + "pulls/42/files?alma=review-v1#diff", true, false, false},
		{repo + "pulls/42/commits/f8a90d981ce7", true, false, false},
		{repo + "pulls/42/files/f493642..f8a90d9", true, false, false},
		{repo + "pulls/42/files/reviews/submit", false, false, false},
		{repo + "pulls/43/commits/f8a90d981ce7", false, false, false},
		{repo + "pulls/420/files", false, false, false},
		{site + "user/login", true, true, false},
		{repo + "actions/runs/2/jobs/0", false, true, false},
		{repo + "actions/runs/2/jobs/0/logs", false, true, true},
		{repo + "actions/runs/2/artifacts/pkg", false, false, false},
		{site + "dev/other/actions", false, false, false},
		{repo + "pulls/42/files/%2e%2e/settings", false, false, false},
		{"https://git.test.evil/team/user/login", false, false, false},
	} {
		if files.allows(site, repo, tc.url, false) != tc.files || files.allows(site, repo, tc.url, true) ||
			actions.allows(site, repo, tc.url, false) != tc.actions || actions.allows(site, repo, tc.url, true) != tc.download {
			t.Errorf("unexpected review scope: %s", tc.url)
		}
	}
}

func TestCollabCodeTarget(t *testing.T) {
	const host = "https://git.test/team/"
	const repo = host + "dev/code/"
	for suffix, kind := range map[string]string{"": "branches", "pulls/42": "pull", "issues/42": "issue", "commit/" + strings.Repeat("f", 40): "commit"} {
		loc, ok := codeTarget(host, repo, repo+suffix)
		if !ok || loc.kind != kind || (kind == "pull" || kind == "issue") && loc.number != "42" {
			t.Fatal(suffix, loc)
		}
	}
	for _, raw := range []string{host + "dev/other/pulls/42", repo + "pulls/42?x=1", repo + "pulls/42/comments", repo + "commit/abc", repo + "../code/issues/4", "https://git.test/dev/code/pulls/42", "https://github.com/dev/code/pulls/42"} {
		if _, ok := codeTarget(host, repo, raw); ok {
			t.Fatal(raw)
		}
	}
}

func TestCollabCodeSelectionCancels(t *testing.T) {
	const id = "10000000-0000-4000-8000-000000000001"
	cancelled := false
	flow := &linkFlow{code: &codeBrowser{lines: []string{"private"}}, cancel: func() { cancelled = true }}
	s := collabState{ready: true, shown: true, panel: "https://panel.test/", gitea: "https://git.test/", links: linkSession{nonce: "current", selection: linkSelection{Epoch: 3}, flow: flow}}
	m := collabMessage{ID: "current", Type: "openCode", Payload: `{"epoch":4,"user":"` + id + `","project":"` + id + `","task":"","version":"","url":"https://git.test/dev/code/pulls/2"}`}
	s.contextEvent(s.panel+"projects/"+id+"/overview", m)
	if !cancelled || s.links.flow == nil || s.links.flow.code == nil || len(s.links.flow.code.lines) > 0 {
		t.Fatal("previous PR remained visible")
	}
	next := s.links.flow
	s.contextEvent(s.panel+"projects/"+id+"/overview", m)
	if s.links.flow != next {
		t.Fatal("replayed selection")
	}
}
func TestCollabCodeDiffLocation(t *testing.T) {
	b := codeBrowser{here: codeLocation{kind: "diff"}, lines: []string{"diff --git a/a b/a", "@@ -3,2 +5,3 @@", "-old", "+new", "+more", " same", "@@ -9 +12 @@", "-gone", "+added", "diff --git a/b b/b", "@@ -0,0 +1 @@", "+start"}}
	b.patch = codeHunks(b.lines)
	for row, want := range map[int]string{3: "a/a b/a · 旧行 3", 6: "a/a b/a · 新行 7", 8: "a/a b/a · 旧行 9", 12: "a/b b/b · 新行 1"} {
		b.selected = row
		if got := b.selectionLabel(); got != want {
			t.Fatalf("row %d: %s", row, got)
		}
	}
}
func TestCollabCodeSyncKeepsOnlyLocator(t *testing.T) {
	cancelled := false
	old := &linkFlow{cancel: func() { cancelled = true }, code: &codeBrowser{here: codeLocation{kind: "reviews", number: "5"}, lines: []string{"private"}}}
	s := collabState{ready: true, shown: true, links: linkSession{nonce: "current", selection: linkSelection{Epoch: 2, User: "owner"}, flow: old}}
	s.refreshCode(collabMessage{ID: "current", Payload: `{"epoch":3,"user":"owner"}`})
	f := s.links.flow
	if !cancelled || f == nil || f == old || f.code.here != old.code.here || len(f.code.lines) != 0 || s.links.selection.Epoch != 3 {
		t.Fatal("lost review locator or kept old private page")
	}
}
