package memories

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/nodebridge"
)

// merging is an env whose one cluster of two the model rewrites as two
// others, deleting both.
func merging(t *testing.T) *simEnv {
	e := newSimEnv(t)
	e.s.svc.Embed = func(context.Context, *string) (*nodebridge.MemoryEmbedding, error) {
		return &nodebridge.MemoryEmbedding{Failed: true, Text: "offline"}, nil
	}
	e.answer = func(ids []string) string {
		del, _ := json.Marshal(ids)
		return `{"delete":` + string(del) + `,"synthesize":[{"content":"first half","durability":"permanent"},{"content":"second half","durability":"permanent"}]}`
	}
	e.add(t, "a", metaTop, at(1)...)
	e.add(t, "b", metaLow, at(0.93)...)
	return e
}

func (e *simEnv) contents(t *testing.T) string {
	t.Helper()
	rows, err := e.db.Query(`SELECT content FROM memories ORDER BY content`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "|")
}

func TestSleepMergeWritesThenArchives(t *testing.T) {
	e := merging(t)
	if _, _, llm := e.run(t, nil); llm != 2 {
		t.Fatalf("archived %v", llm)
	}
	if s := e.contents(t); s != "first half|second half" {
		t.Fatal(s)
	}
	if s := e.archived(t); strings.Count(s, ":llm_merge") != 2 {
		t.Fatal(s)
	}
}

// The memories a merge replaces are archived only once all that replaces
// them is written (Discord: Been).
func TestSleepKeepsMemoriesWhenTheMergeCantBeWritten(t *testing.T) {
	for _, bad := range []string{"first half", "second half"} {
		e := merging(t)
		exec(t, e.db, `CREATE TRIGGER full BEFORE INSERT ON memories WHEN NEW.content = '`+bad+`' BEGIN SELECT RAISE(ABORT, 'disk is full'); END`)
		if _, _, llm := e.run(t, nil); llm != 0 {
			t.Fatalf("%s: archived %v", bad, llm)
		}
		if s := e.contents(t); s != "content a|content b" {
			t.Fatalf("%s: left %s", bad, s)
		}
		if s := e.archived(t); s != "" {
			t.Fatalf("%s: archived %s", bad, s)
		}
	}
}

func TestSleepRejectAfterSynthesis(t *testing.T) {
	for _, retain := range []bool{false, true} {
		e := merging(t)
		ctx := t.Context()
		if err := ensureLineageTables(ctx, e.db); err != nil {
			t.Fatal(err)
		}
		exec(t, e.db, `INSERT INTO memory_lineage_edges (id,memory_id,source_kind,source_id,relation,created_at) VALUES ('edge','b','task_node','g:n','derived_from','now')`)
		if retain {
			e.answer = func([]string) string {
				return `{"delete":["a"],"synthesize":[{"content":"first half"},{"content":"second half"}]}`
			}
		}
		e.run(t, nil)
		if archive := e.archived(t); !strings.Contains(archive, "a>") || strings.Contains(archive, "b>") == retain {
			t.Fatalf("retain=%v archive=%s", retain, archive)
		}
		recall := func() int {
			hits, err := e.s.svc.searchWords(ctx, e.db, "half", searchOpts{limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			return len(hits)
		}
		if recall() != 2 {
			t.Fatal("missing synthesized memories before rejection")
		}
		if _, err := e.s.svc.PropagateNodeInvalidation(ctx, "g", "n", "rejected"); err != nil {
			t.Fatal(err)
		}
		if recall() != 0 {
			t.Fatalf("retain=%v: synthesis survived task rejection", retain)
		}
	}
}

func TestSleepLineageWriteFailure(t *testing.T) {
	e := merging(t)
	if err := ensureLineageTables(t.Context(), e.db); err != nil {
		t.Fatal(err)
	}
	exec(t, e.db, `CREATE TRIGGER fail_edge BEFORE INSERT ON memory_lineage_edges WHEN (SELECT content FROM memories WHERE id=NEW.memory_id)='second half' BEGIN SELECT RAISE(ABORT,'edge failed'); END`)
	e.run(t, nil)
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM memory_lineage_edges`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 || e.contents(t) != "content a|content b" || e.archived(t) != "" {
		t.Fatalf("partial merge: %d edges, %s, archive %s", n, e.contents(t), e.archived(t))
	}
}

func TestSleepInvalidationDuringEmbedding(t *testing.T) {
	e := merging(t)
	embed := e.s.svc.Embed
	e.s.svc.Embed = func(ctx context.Context, text *string) (*nodebridge.MemoryEmbedding, error) {
		if _, err := PropagateSourceInvalidation(ctx, e.db, "memory", "b", "rejected", "invalidated"); err != nil {
			t.Fatal(err)
		}
		return embed(ctx, text)
	}
	e.run(t, nil)
	if e.contents(t) != "content a|content b" || e.archived(t) != "" {
		t.Fatal("stale synthesis committed")
	}
}
