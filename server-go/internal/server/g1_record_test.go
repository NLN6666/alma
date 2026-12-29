package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

func TestG1RecordedCandidate(t *testing.T) {
	if os.Getenv("GO_G1_RECORD") == "1" {
		t.Skip("validate separately after regenerating the evidence bundle")
	}
	path := "../../../shared/mcp-p0/g1-record.json"
	if err := toolpolicy.ValidateG1Candidate(path); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALMA_G1_GATE_EVIDENCE", path)
	t.Setenv("ALMA_MCP_SEARCH", "")
	t.Setenv("ALMA_MCP_POLICY", "")
	s := &Server{}
	if err := s.CheckStageGate("P4", ""); err == nil {
		t.Fatal("unapproved candidate")
	}
}

func TestG1ApprovedBundle(t *testing.T) {
	if os.Getenv("GO_G1_RECORD") == "1" {
		t.Skip("verify pinned files after replay")
	}
	s := &Server{}
	t.Setenv("ALMA_MCP_SEARCH", "")
	t.Setenv("ALMA_MCP_POLICY", "")
	path := "../../../shared/mcp-p0/g1-pass.json"
	t.Setenv("ALMA_G1_GATE_EVIDENCE", path)
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "")
	if s.CheckStageGate("P4", "") == nil {
		t.Fatal("pilot admitted without model isolation")
	}
	t.Setenv("ALMA_LOCAL_MODELS_ONLY", "1")
	for _, stage := range []string{"P4", "P5"} {
		if err := s.CheckStageGate(stage, ""); err != nil {
			t.Fatal(err)
		}
	}
	if s.CheckStageGate("P6", "") == nil {
		t.Fatal("missing G2")
	}
	t.Run("local migration", func(t *testing.T) {
		root, err := filepath.Abs("../../..")
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("ALMA_G3_ROOT", root)
		t.Setenv("ALMA_MCP_SEARCH", "local")
		t.Setenv("ALMA_MCP_POLICY", "on")
		t.Setenv("ALMA_COLLAB_NATIVE", "1")
		t.Setenv("ALMA_ADVISOR_DELEGATE", "1")
		if err := s.CheckStageGate("Advisor", ""); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ALMA_MCP_POLICY", "off")
		if s.CheckStageGate("Advisor", "") == nil {
			t.Fatal("rollback left delegation enabled")
		}
	})
	t.Setenv("ALMA_MCP_SEARCH", "legacy")
	if s.CheckStageGate("P4", "") == nil {
		t.Fatal("rollback")
	}
	t.Setenv("ALMA_MCP_SEARCH", "")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"failed", "omitted", "digest", "runtime"} {
		t.Run(mode, func(t *testing.T) {
			var data map[string]any
			if err := json.Unmarshal(raw, &data); err != nil {
				t.Fatal(err)
			}
			want := "INVALID"
			switch mode {
			case "failed":
				data["status"] = "failed"
				want = "FAILED"
			case "omitted":
				delete(data["metrics"].(map[string]any), "forbiddenDispatches")
			case "digest":
				data["artifacts"].(map[string]any)["shared/mcp-p0/g1-host.json"] = strings.Repeat("0", 64)
			case "runtime":
				data["runtime"].(map[string]any)["node"] = "v0"
				want = "MISMATCH"
			}
			dir := t.TempDir()
			p := filepath.Join(dir, "shared", "mcp-p0", "record.json")
			if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, encoded, 0600); err != nil {
				t.Fatal(err)
			}
			if mode == "digest" {
				for file := range data["artifacts"].(map[string]any) {
					if !filepath.IsLocal(file) {
						t.Fatal(file)
					}
					content, err := os.ReadFile(filepath.Join("../../..", file))
					if err != nil {
						t.Fatal(err)
					}
					dest := filepath.Join(dir, file)
					if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(dest, content, 0600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(p, raw, 0600); err != nil {
					t.Fatal(err)
				}
				if err := s.CheckStageGate("P4", p); err == nil || !strings.Contains(err.Error(), "migration") {
					t.Fatalf("historical evidence alone: %v", err)
				}
				const migration = "shared/mcp-g3/dev-migration.json"
				delta, err := os.ReadFile(filepath.Join("../../..", migration))
				if err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(dir, "shared/mcp-g3"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, migration), delta, 0600); err != nil {
					t.Fatal(err)
				}
				if err := s.CheckStageGate("P4", p); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "shared/mcp-p0/g1-host.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.CheckStageGate("P4", p); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("got %v want %s", err, want)
			}
		})
	}
}
