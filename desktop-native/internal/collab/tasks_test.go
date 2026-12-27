package collab

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestExtractSubmissionPullsBoundAndManual(t *testing.T) {
	// Unbound repository: accepts GitHub/Gitea/GitLab PR/MR links, deduplicates case-insensitively.
	text := "See https://github.com/Org/Repo/pull/12 and https://GITHUB.COM/org/repo/pull/12, " +
		"also https://git.example.com/team/app/pulls/7 and https://gitlab.example.com/a/b/-/merge_requests/3!"
	pulls := ExtractSubmissionPulls(text, "", "")
	if len(pulls) != 3 {
		t.Fatalf("expected 3 unique manual pulls, got %d: %+v", len(pulls), pulls)
	}
	if pulls[0].Provider != "github.com" || pulls[0].Repo != "Org/Repo" || pulls[0].PrNumber != 12 {
		t.Fatalf("unexpected pull[0]: %+v", pulls[0])
	}
	if pulls[1].PrNumber != 7 || pulls[2].PrNumber != 3 {
		t.Fatalf("unexpected pulls[1..2]: %+v", pulls[1:])
	}

	// Bound repository: only links under bound repo's /pulls/N count; bare #12 and other hosts are ignored.
	boundText := "Fixed #99, external https://github.com/x/y/pull/1, valid https://gitea.local/course/proj/pulls/42 and https://gitea.local/course/proj/pulls/42."
	bp := ExtractSubmissionPulls(boundText, "course/proj", "https://gitea.local/course/proj/")
	if len(bp) != 1 {
		t.Fatalf("expected 1 bound pull, got %d: %+v", len(bp), bp)
	}
	if bp[0].Provider != "gitea.local" || bp[0].Repo != "course/proj" || bp[0].PrNumber != 42 || bp[0].Url != "https://gitea.local/course/proj/pulls/42" {
		t.Fatalf("unexpected bound pull: %+v", bp[0])
	}
}

func TestExtractMentionsAndUncertainErrors(t *testing.T) {
	members := []ProjectMemberView{
		{UserID: "u1", UserName: "alice"},
		{UserID: "u2", UserName: "alice2"},
		{UserID: "u3", UserName: "bob"},
	}
	got := ExtractMentions("Hi @alice2, please check with @alice and @alice again. Ignore email@alice.com.", members)
	if len(got) != 2 || got[0] != "u2" || got[1] != "u1" {
		t.Fatalf("unexpected mentions: %v", got)
	}

	if !IsUncertainCommandError(io.ErrUnexpectedEOF) {
		t.Fatal("expected EOF to be uncertain")
	}
	if !IsUncertainCommandError(&APIError{Status: 502, Code: "HTTP_502"}) {
		t.Fatal("expected 502 to be uncertain")
	}
	if !IsUncertainCommandError(&APIError{Status: 0, Code: "COMMAND_OUTCOME_UNKNOWN"}) {
		t.Fatal("expected COMMAND_OUTCOME_UNKNOWN to be uncertain")
	}
	if IsUncertainCommandError(&APIError{Status: 503, Code: "AUDIT_UNAVAILABLE"}) {
		t.Fatal("AUDIT_UNAVAILABLE must not be uncertain")
	}
	if IsUncertainCommandError(&APIError{Status: 507, Code: "FILE_STORAGE_FULL"}) {
		t.Fatal("507 FILE_STORAGE_FULL must not be uncertain")
	}
	if IsUncertainCommandError(&APIError{Status: 409, Code: "VERSION_CONFLICT"}) {
		t.Fatal("409 VERSION_CONFLICT must not be uncertain")
	}
	if !strings.Contains(DescribeError(&APIError{Status: 403, Code: "SELF_REVIEW"}), "自审") {
		t.Fatal("expected Chinese self-review error description")
	}
	_ = errors.New("")
}

type uploadCaptureRT struct {
	t      *testing.T
	calls  []string
	keys   []string
	fields []int
}

func (rt *uploadCaptureRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/auth/csrf" {
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"token":"csrf-123"}`)),
		}, nil
	}
	if req.URL.Path != "/api/files" {
		rt.t.Fatalf("unexpected path: %s", req.URL.Path)
	}
	rt.calls = append(rt.calls, req.URL.RawQuery)
	rt.keys = append(rt.keys, req.Header.Get("Idempotency-Key"))
	if req.Header.Get("X-CSRF-Token") != "csrf-123" {
		rt.t.Fatalf("missing csrf header")
	}
	if req.Header.Get("Origin") != "https://collab.local" {
		rt.t.Fatalf("unexpected origin: %s", req.Header.Get("Origin"))
	}
	mr, err := req.MultipartReader()
	if err != nil {
		rt.t.Fatalf("bad multipart: %v", err)
	}
	count := 0
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			rt.t.Fatalf("read part: %v", err)
		}
		if p.FormName() != "file" {
			rt.t.Fatalf("expected form field 'file', got %q", p.FormName())
		}
		data, _ := io.ReadAll(p)
		if !bytes.Equal(data, []byte("hello")) {
			rt.t.Fatalf("unexpected file body: %q", data)
		}
		count++
	}
	rt.fields = append(rt.fields, count)
	return &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"fileId":"f-1","name":"a.txt","size":5}`)),
	}, nil
}

func TestUploadAttachmentQueryShapesAndIdempotency(t *testing.T) {
	rt := &uploadCaptureRT{t: t}
	client, err := NewClient("https://collab.local", ClientOptions{Transport: rt})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ver := Int64(3)
	// 1 param: project file
	if _, err := client.UploadAttachment(ctx, "p1", "", nil, "k1", "a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	// 2 params: comment / review / milestone file (no expectedVersion)
	if _, err := client.UploadAttachment(ctx, "p1", "n1", nil, "k2", "a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	// 3 params: submission file (with expectedVersion)
	if _, err := client.UploadAttachment(ctx, "p1", "n1", &ver, "k3", "a.txt", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if len(rt.calls) != 3 {
		t.Fatalf("expected 3 uploads, got %d", len(rt.calls))
	}
	if rt.calls[0] != "projectId=p1" {
		t.Fatalf("project upload query mismatch: %q", rt.calls[0])
	}
	if rt.calls[1] != "nodeId=n1&projectId=p1" || strings.Contains(rt.calls[1], "expectedVersion") {
		t.Fatalf("comment upload query mismatch: %q", rt.calls[1])
	}
	if rt.calls[2] != "expectedVersion=3&nodeId=n1&projectId=p1" {
		t.Fatalf("submission upload query mismatch: %q", rt.calls[2])
	}
	for i, cnt := range rt.fields {
		if cnt != 1 {
			t.Fatalf("call %d expected 1 multipart field, got %d", i, cnt)
		}
	}
	if rt.keys[0] != "k1" || rt.keys[1] != "k2" || rt.keys[2] != "k3" {
		t.Fatalf("idempotency keys mismatch: %v", rt.keys)
	}
}
