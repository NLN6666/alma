package collab

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type previewMockRT struct {
	mu           sync.Mutex
	seenHeader   []string
	seenQueries  []string
	seenBaseline []string
	hidden       bool
	ended        bool
	availableCh  chan struct{}
}

func (rt *previewMockRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/auth/csrf" {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"token":"csrf-p"}`)),
		}, nil
	}
	if req.URL.Path == "/api/preview/start" {
		exp := time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"contextId":"ctx-1","expiresAt":"` + exp + `","token":"` + strings.Repeat("a", 64) + `"}`)),
		}, nil
	}
	rt.mu.Lock()
	rt.seenHeader = append(rt.seenHeader, req.Header.Get("X-Preview-Context"))
	rt.seenQueries = append(rt.seenQueries, req.URL.Path+"?"+req.URL.RawQuery)
	rt.mu.Unlock()

	switch req.URL.Path {
	case "/api/preview/snapshot":
		rt.mu.Lock()
		isHidden := rt.hidden
		rt.mu.Unlock()
		if isHidden {
			return &http.Response{StatusCode: 204, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		}
		manifest := []ProjectManifestEntry{{Key: "project", Fingerprint: fpOf("preview:root")}}
		snap := ProjectSnapshot{
			ProjectProjection: ProjectProjection{
				ProjectID: "p-1", Name: "PreviewProj", GraphRevision: 1, LayoutRevision: 1, Seq: 1,
				StreamEpoch: "e-1", TimeZone: "UTC", PermissionVersion: ProjectPermissionVersion{Global: 1, Project: 1},
				AssignableMembers: []ProjectMemberView{}, Nodes: []ProjectTaskView{}, EffectiveEdges: []ProjectEdgeView{},
				RemovableMembers: []RemovableProjectMember{}, Roles: []ProjectRoleView{}, DirectTimeZoneGrants: []ProjectDirectTimeZoneGrant{},
				Modules: []ProjectModuleView{},
			},
			ContextID: "ctx-1", ProjectionSchemaVersion: ProjectionSchemaVersion,
			ViewDigest: ManifestDigest(manifest), ValidUntil: time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339),
			BaselineProof: fpOf("preview:proof"), Manifest: manifest,
		}
		raw, _ := json.Marshal(snap)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil

	case "/api/preview/events":
		body, _ := io.ReadAll(req.Body)
		rt.mu.Lock()
		rt.seenBaseline = append(rt.seenBaseline, string(body))
		isHidden := rt.hidden
		ch := rt.availableCh
		rt.mu.Unlock()
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			if isHidden {
				_, _ = io.WriteString(pw, "event: preview.hidden\ndata: {}\n\n")
				select {
				case <-ch:
					_, _ = io.WriteString(pw, "event: preview.available\ndata: {}\n\n")
				case <-req.Context().Done():
				}
			} else {
				_, _ = io.WriteString(pw, "event: sync.ready\ndata: {}\n\n")
				<-req.Context().Done()
			}
		}()
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: pr}, nil

	case "/api/preview/read/tasks/n-1":
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"projectId":"p-1","task":{"id":"n-1","title":"T","description":"","state":"Ready","assigneeIds":[],"version":"1","x":0,"y":0,"awaitingUpstream":false,"completionStale":false,"effectiveJoin":"ALL","manualReleaseRequired":false,"manualReleased":false,"checklist":[],"accessLimited":false,"viewerIds":[],"deputyAssigneeIds":[],"deliverable":"Text","commentCount":0,"milestone":false,"workTotals":[],"signoffs":[]},"executionCycle":"1","completionRevision":"0","capabilities":{"canStart":false,"canSubmit":false,"canReview":false,"canApprove":false,"canRevalidate":false,"canRelease":false,"canIssueOverride":false,"canStartWithOverride":false,"canSetArchive":false,"canDelete":false,"canEditDue":false,"canAttachFiles":false},"reviewEvidence":[],"history":[],"validations":[],"isOverdue":false,"currentAttachments":[]}`)),
		}, nil

	case "/api/preview/end":
		rt.mu.Lock()
		rt.ended = true
		rt.mu.Unlock()
		return &http.Response{StatusCode: 204, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
	}
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":"NOT_FOUND"}`))}, nil
}

func TestPreviewClientAndSyncHiddenAvailableAndTokenForget(t *testing.T) {
	rt := &previewMockRT{hidden: true, availableCh: make(chan struct{})}
	c, err := NewClient("https://collab.local", ClientOptions{Transport: rt})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := c.StartPreview(context.Background(), "p-1", []string{"Member"})
	if err != nil {
		t.Fatal(err)
	}

	// Verify TaskDetail sends exact 2 params (without before) vs 3 params (with before).
	before := Int64(2)
	if _, err := pc.TaskDetail(context.Background(), "n-1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pc.TaskDetail(context.Background(), "n-1", &before); err != nil {
		t.Fatal(err)
	}

	phases := make(chan SyncPhase, 10)
	ps := NewPreviewSync(pc, ProjectSyncOptions{
		OnChange: func(s ProjectSyncState) { phases <- s.Phase },
	})
	ps.Start()
	defer ps.Stop()

	waitPhase := func(want SyncPhase) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case p := <-phases:
				if p == want {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for phase %s", want)
			}
		}
	}
	waitPhase(SyncHidden)
	rt.mu.Lock()
	if len(rt.seenBaseline) == 0 || !strings.Contains(rt.seenBaseline[0], `"baseline":null`) {
		t.Fatalf("expected explicit baseline:null on hidden preview events, got %v", rt.seenBaseline)
	}
	rt.hidden = false
	close(rt.availableCh)
	rt.mu.Unlock()

	waitPhase(SyncLive)
	ps.Stop()

	if err := pc.End(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := pc.Summary(context.Background()); err == nil {
		t.Fatal("expected Summary to fail after Forget/End")
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !rt.ended {
		t.Fatal("expected /api/preview/end to be called")
	}
	if rt.seenQueries[0] != "/api/preview/read/tasks/n-1?contextId=ctx-1&projectId=p-1" {
		t.Fatalf("unexpected 2-param query: %s", rt.seenQueries[0])
	}
	if rt.seenQueries[1] != "/api/preview/read/tasks/n-1?before=2&contextId=ctx-1&projectId=p-1" {
		t.Fatalf("unexpected 3-param query: %s", rt.seenQueries[1])
	}
	for _, h := range rt.seenHeader {
		if h != strings.Repeat("a", 64) {
			t.Fatalf("missing X-Preview-Context header: %q", h)
		}
	}
}

type adminCaptureRT struct {
	t      *testing.T
	last   *http.Request
	bodies []string
}

func (rt *adminCaptureRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/auth/csrf" {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"token":"csrf-a"}`))}, nil
	}
	rt.last = req
	if req.Body != nil {
		b, _ := io.ReadAll(req.Body)
		rt.bodies = append(rt.bodies, string(b))
	}
	switch req.URL.Path {
	case "/api/audit":
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"entries":[],"nextBefore":null,"total":0,"pageSize":50}`))}, nil
	case "/api/audit/export":
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"text/csv; charset=utf-8"}, "Content-Disposition": {`attachment; filename="collabpanel-audit.csv"`}},
			Body:       io.NopCloser(strings.NewReader("auditId,action\n")),
		}, nil
	case "/api/projects/p-1/roster/commit":
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"receipt":{"createdAccounts":1,"reusedAccounts":0,"addedMembers":1,"assignedRoles":0},"initialAccounts":[],"replay":false,"giteaBatch":null}`))}, nil
	}
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":"NOT_FOUND"}`))}, nil
}

func TestAuditQueryExportAndRosterHeaders(t *testing.T) {
	rt := &adminCaptureRT{t: t}
	c, err := NewClient("https://collab.local", ClientOptions{Transport: rt})
	if err != nil {
		t.Fatal(err)
	}
	action := "auth.login.known"
	if _, err := c.ListAudit(context.Background(), "", AuditFilter{IncludeSecurity: true, Action: &action}, &AuditCursor{OccurredAt: "2026-01-01T00:00:00Z", AuditID: "id-1"}); err != nil {
		t.Fatal(err)
	}
	q := rt.last.URL.RawQuery
	if !strings.Contains(q, "includeSecurity=true") || !strings.Contains(q, "action=auth.login.known") || !strings.Contains(q, "beforeId=id-1") {
		t.Fatalf("unexpected audit query: %s", q)
	}
	csvBytes, err := c.ExportAudit(context.Background(), "", AuditFilter{IncludeSecurity: true})
	if err != nil {
		t.Fatal(err)
	}
	if rt.last.URL.RawQuery != "" {
		t.Fatalf("export must send zero query params, got %q", rt.last.URL.RawQuery)
	}
	if !strings.Contains(string(csvBytes), "auditId,action") {
		t.Fatalf("unexpected csv: %q", string(csvBytes))
	}
	if _, err := c.CommitRoster(context.Background(), "p-1", "roster.csv", []byte("a,b\n"), "tok-123", "p w+d"); err != nil {
		t.Fatal(err)
	}
	if rt.last.Header.Get("X-Roster-Preview") != "tok-123" {
		t.Fatalf("missing X-Roster-Preview")
	}
	if rt.last.Header.Get("X-Roster-Password") != "p%20w%2Bd" {
		t.Fatalf("unexpected X-Roster-Password: %q", rt.last.Header.Get("X-Roster-Password"))
	}
}

func TestTemplateFromProjectStripsRuntimeHistory(t *testing.T) {
	join := "ANY"
	man := true
	arch := "2026-01-01T00:00:00Z"
	due := "2026-02-01T00:00:00Z"
	mid := "m-old"
	proj := &ProjectProjection{
		Name:    "Course",
		Modules: []ProjectModuleView{{ID: mid, Name: "Backend", Leads: []ProjectModuleLead{{UserID: "u1"}}}},
		Nodes: []ProjectTaskView{
			{
				ID: "n1", Title: "Active1", Description: "d1", State: "Done", AssigneeIDs: []string{"u1"},
				DueAt: &due, ConfiguredJoin: &join, ConfiguredManualReleaseReq: &man,
				X: 10, Y: 20, Deliverable: "Files", ModuleID: &mid,
				Checklist: []TaskChecklistItem{{ID: "c1", Text: "check", Required: true, Checked: true}},
			},
			{ID: "n2", Title: "Archived", ArchivedAt: &arch, State: "Ready"},
		},
		ConfiguredEdges: []ProjectEdgeView{
			{FromNodeID: "n1", ToNodeID: "n2", Threshold: "Done"},
		},
	}
	tpl := TemplateFromProject(proj)
	if len(tpl.Nodes) != 1 || len(tpl.Modules) != 1 || len(tpl.Edges) != 0 {
		t.Fatalf("unexpected template shape: nodes=%d mods=%d edges=%d", len(tpl.Nodes), len(tpl.Modules), len(tpl.Edges))
	}
	n := tpl.Nodes[0]
	if n.NodeID == "n1" || *n.ModuleID != tpl.Modules[0].ModuleID || n.RoleKey != nil || n.DueOffsetDays != nil {
		t.Fatalf("expected re-minted UUIDs & stripped runtime fields, got %+v", n)
	}
	if n.Join != "ANY" || !n.ManualReleaseRequired || len(n.Checklist) != 1 || n.Checklist[0].Text != "check" {
		t.Fatalf("expected preserved structure, got %+v", n)
	}
}
