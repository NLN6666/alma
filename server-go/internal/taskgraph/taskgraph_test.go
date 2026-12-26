package taskgraph

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/yetone/alma/server-go/internal/store"
)

func TestMermaidSharedVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "shared", "lib", "testdata", "task_graph_vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vec struct {
		Scenarios []struct {
			Name        string `json:"name"`
			Nodes       []Node `json:"nodes"`
			Edges       []Edge `json:"edges"`
			WantMermaid string `json:"wantMermaid"`
		} `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &vec); err != nil {
		t.Fatal(err)
	}
	for _, sc := range vec.Scenarios {
		t.Run(sc.Name, func(t *testing.T) {
			got := RenderMermaid(sc.Nodes, sc.Edges)
			if got != sc.WantMermaid {
				t.Fatalf("mismatch:\ngot:\n%s\n\nwant:\n%s", got, sc.WantMermaid)
			}
		})
	}
}

func TestStoreUpsertConflictAndCascade(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "tg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	var invalidated []string
	svc := &Service{
		DB: func() *sql.DB { return db },
		OnNodeInvalidated: func(_ context.Context, gid, nid, _ string) ([]string, error) {
			invalidated = append(invalidated, gid+":"+nid)
			return []string{"m_derived"}, nil
		},
	}
	t1, t3, t4 := "Vector baseline", "Reranker", "RRF"
	if _, _, _, _, err := svc.UpsertNode(ctx, UpsertNodeInput{GraphID: "sw_aqua", ID: "N01", Title: &t1, Status: "done"}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := svc.UpsertNode(ctx, UpsertNodeInput{GraphID: "sw_aqua", ID: "N03", Title: &t3, Status: "in_progress", DependsOn: []string{"N01"}}); err != nil {
		t.Fatal(err)
	}
	n4, rev4, _, _, err := svc.UpsertNode(ctx, UpsertNodeInput{GraphID: "sw_aqua", ID: "N04", Title: &t4, Status: "done", DependsOn: []string{"N03"}})
	if err != nil {
		t.Fatal(err)
	}
	stale := n4.Revision - 1
	if _, _, _, _, err := svc.UpsertNode(ctx, UpsertNodeInput{GraphID: "sw_aqua", ID: "N04", ExpectedRevision: &stale}); err == nil {
		t.Fatal("expected revision conflict")
	} else {
		var te *Error
		if !errors.As(err, &te) || te.Status != 409 {
			t.Fatalf("expected 409 error, got %v", err)
		}
	}
	act := "Recall dropped"
	_, _, reverify, inv, err := svc.UpsertNode(ctx, UpsertNodeInput{GraphID: "sw_aqua", ID: "N03", Status: "rejected", Actual: &act})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reverify, []string{"N04"}) {
		t.Fatalf("reverify=%v, want [N04]", reverify)
	}
	if !reflect.DeepEqual(inv, []string{"m_derived"}) || !reflect.DeepEqual(invalidated, []string{"sw_aqua:N03"}) {
		t.Fatalf("invalidated=%v hook=%v", inv, invalidated)
	}
	snap, err := svc.GetGraph(ctx, "sw_aqua", "", "", rev4)
	if err != nil {
		t.Fatal(err)
	}
	changed := snap["changedNodes"].([]Node)
	if len(changed) != 2 {
		t.Fatalf("expected 2 changed nodes since rev %d, got %d", rev4, len(changed))
	}
}
