package app

import (
	"strings"
	"testing"
)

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
	s := collabState{shown: true, panel: "https://panel.test/", gitea: "https://git.test/", links: linkSession{selection: linkSelection{Epoch: 3}, flow: flow}}
	s.dropFlow()
	s.links.selection = linkSelection{Epoch: 4, User: id, Project: id}
	s.links.flow = &linkFlow{target: linkIdentity{Project: id, User: id}, code: &codeBrowser{url: "https://git.test/dev/code/pulls/2"}}
	if !cancelled || s.links.flow == nil || s.links.flow.code == nil || len(s.links.flow.code.lines) > 0 {
		t.Fatal("previous PR remained visible")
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
	s := collabState{shown: true, links: linkSession{selection: linkSelection{Epoch: 2, User: "owner"}, flow: old}}
	s.invalidateCodeSelection()
	f := s.links.flow
	if !cancelled || f == nil || f == old || f.code.here != old.code.here || len(f.code.lines) != 0 || s.links.selection.Epoch != 3 {
		t.Fatal("lost review locator or kept old private page")
	}
}
