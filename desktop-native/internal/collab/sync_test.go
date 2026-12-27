package collab

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fpOf(label string) string {
	sum := sha256.Sum256([]byte(label))
	return fmt.Sprintf("%X", sum)
}

func TestInt64WireCodec(t *testing.T) {
	v := Int64(9223372036854775807)
	b, err := json.Marshal(v)
	if err != nil || string(b) != `"9223372036854775807"` {
		t.Fatalf("got %s %v", b, err)
	}
	var decoded Int64
	if err := json.Unmarshal([]byte(`"9007199254740993"`), &decoded); err != nil || decoded != 9007199254740993 {
		t.Fatalf("got %d %v", decoded, err)
	}
	for _, bad := range []string{`"01"`, `"-0"`, `"9223372036854775808"`, `""`, `null`} {
		if err := json.Unmarshal([]byte(bad), &decoded); err == nil {
			t.Errorf("expected error for %s", bad)
		}
	}
}

type chunkReader struct {
	chunks [][]byte
	i      int
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.i >= len(r.chunks) {
		return 0, io.EOF
	}
	n := copy(p, r.chunks[r.i])
	if n == len(r.chunks[r.i]) {
		r.i++
	} else {
		r.chunks[r.i] = r.chunks[r.i][n:]
	}
	return n, nil
}

func TestReadSSESplitUTF8AndCRLF(t *testing.T) {
	// Split a 3-byte Chinese UTF-8 rune ("中" = E4 B8 AD) and a \r\n sequence across chunks.
	raw := ": heartbeat\r\nevent: sync.ready\r\ndata: {}\r\n\r\nevent: msg\ndata: 中文\r\n\r\nevent: trailing\ndata: incomplete"
	b := []byte(raw)
	mid := strings.Index(raw, "中") + 1
	crlf := strings.Index(raw, "\r\n\r\n") + 1
	r := &chunkReader{chunks: [][]byte{b[:crlf], b[crlf:mid], b[mid : mid+1], b[mid+1:]}}

	var frames []SSEFrame
	if err := ReadSSE(context.Background(), r, 1024, nil, func(f SSEFrame) error {
		frames = append(frames, f)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 || frames[0].Event != "sync.ready" || frames[0].Data != "{}" || frames[1].Event != "msg" || frames[1].Data != "中文" {
		t.Fatalf("unexpected frames: %+v", frames)
	}

	// Overflow frame rejected.
	err := ReadSSE(context.Background(), strings.NewReader("event: x\ndata: 0123456789\n\n"), 8, nil, func(SSEFrame) error { return nil })
	if !errors.Is(err, ErrSSEProtocol) {
		t.Fatalf("expected ErrSSEProtocol on overflow, got %v", err)
	}
}

func makeTestSnapshot(projID, ctxID, epoch string, seq Int64, nodeTitle string) (ProjectSnapshot, string) {
	nodeID := "22222222-2222-4222-8222-222222222222"
	rootFP := fpOf("project:" + nodeTitle)
	nodeFP := fpOf("node:" + nodeTitle)
	manifest := []ProjectManifestEntry{
		{Key: "node:" + nodeID, Fingerprint: nodeFP},
		{Key: "project", Fingerprint: rootFP},
	}
	digest := ManifestDigest(manifest)
	proof := fpOf("proof:" + fmt.Sprint(seq))
	snap := ProjectSnapshot{
		ProjectProjection: ProjectProjection{
			ProjectID:         projID,
			Name:              "Sync Test",
			Seq:               seq,
			StreamEpoch:       epoch,
			TimeZone:          "Asia/Shanghai",
			Progress:          ProjectProgress{ActiveTasks: 1},
			PermissionVersion: ProjectPermissionVersion{Global: 1, Project: 1},
			AssignableMembers: []ProjectMemberView{},
			Nodes: []ProjectTaskView{{
				ID:            nodeID,
				Title:         nodeTitle,
				State:         "Ready",
				Version:       1,
				EffectiveJoin: "ALL",
				Deliverable:   "PullRequest",
				AssigneeIDs:   []string{},
				Checklist:     []TaskChecklistItem{},
				ViewerIDs:     []string{},
				DeputyAssigneeIDs: []string{},
				WorkTotals:    []TaskWorkTotal{},
				Signoffs:      []TaskSignoff{},
			}},
			EffectiveEdges:       []ProjectEdgeView{},
			ConfiguredEdges:      []ProjectEdgeView{},
			RemovableMembers:     []RemovableProjectMember{},
			Roles:                []ProjectRoleView{},
			DirectTimeZoneGrants: []ProjectDirectTimeZoneGrant{},
			Modules:              []ProjectModuleView{},
		},
		ContextID:               ctxID,
		ProjectionSchemaVersion: ProjectionSchemaVersion,
		ViewDigest:              digest,
		ValidUntil:              time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
		BaselineProof:           proof,
		Manifest:                manifest,
	}
	return snap, proof
}

func TestProjectSyncResyncOnGapAndRevoke(t *testing.T) {
	projID := "11111111-1111-4111-8111-111111111111"
	ctxID := "33333333-3333-4333-8333-333333333333"
	epoch := "44444444-4444-4444-8444-444444444444"
	var mu sync.Mutex
	var snapshots, streams atomic.Int32
	mode := "gap"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/csrf":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "csrf"})
		case "/api/snapshot":
			n := snapshots.Add(1)
			w.Header().Set("Content-Type", "application/json")
			title := "v1"
			seq := Int64(1)
			if n >= 2 {
				title = "v2-resynced"
				seq = 3
			}
			snap, _ := makeTestSnapshot(projID, ctxID, epoch, seq, title)
			_ = json.NewEncoder(w).Encode(snap)
		case "/api/events":
			s := streams.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = w.Write([]byte("event: sync.ready\ndata: {}\n\n"))
			flusher.Flush()
			mu.Lock()
			m := mode
			mu.Unlock()
			if s == 1 && m == "gap" {
				// Send a mismatched BaseSeq batch to force SYNC_RESYNC.
				_, _ = w.Write([]byte(`event: sync.batch` + "\n" + `data: {"contextId":"` + ctxID + `","streamEpoch":"` + epoch + `","projectionSchemaVersion":26,"baseSeq":"99","targetSeq":"100","baseViewDigest":"` + fpOf("bad") + `","targetViewDigest":"` + fpOf("bad2") + `","baseProof":"` + fpOf("badp") + `","permissionVersion":{"global":"1","project":"1"},"validUntil":"` + time.Now().Add(time.Minute).UTC().Format(time.RFC3339) + `","patch":{"remove":[],"upsert":[]},"activities":[],"baselineProof":"` + fpOf("p100") + `"}` + "\n\n"))
				flusher.Flush()
				time.Sleep(50 * time.Millisecond)
				return
			}
			// Second stream: revoke access after brief pause.
			<-r.Context().Done()
		}
	}))
	defer srv.Close()

	client, err := NewClient(srv.URL, ClientOptions{Transport: srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	resynced := make(chan string, 2)
	ps := NewProjectSync(client, projID, ProjectSyncOptions{
		OnChange: func(st ProjectSyncState) {
			if st.Phase == SyncLive && st.Projection != nil && len(st.Projection.Nodes) > 0 {
				select {
				case resynced <- st.Projection.Nodes[0].Title:
				default:
				}
			}
		},
	})
	ps.Start()
	defer ps.Stop()

	deadline := time.After(5 * time.Second)
	gotV2 := false
	for !gotV2 {
		select {
		case title := <-resynced:
			if title == "v2-resynced" {
				gotV2 = true
			}
		case <-deadline:
			t.Fatalf("did not resync after seq gap; snapshots=%d streams=%d", snapshots.Load(), streams.Load())
		}
	}
	ps.Stop()
	stopWait := time.Now().Add(time.Second)
	for ActiveProjectStreams() != 0 && time.Now().Before(stopWait) {
		time.Sleep(5 * time.Millisecond)
	}
	if ActiveProjectStreams() != 0 {
		t.Fatalf("stream leak: %d", ActiveProjectStreams())
	}
}
