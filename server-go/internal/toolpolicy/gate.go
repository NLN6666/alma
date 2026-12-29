package toolpolicy

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
)

// G1GateEvidence binds the 19 acceptance cases to local replay artifacts.
type G1GateEvidence struct {
	Source     string            `json:"source"`
	Base       string            `json:"base"`
	Artifacts  map[string]string `json:"artifacts"`
	Commands   map[string]string `json:"commands"`
	Status     string            `json:"status"`
	RolledBack bool              `json:"rolledBack"`
	Version    string            `json:"version"`
	Policy     string            `json:"policy"`
	Metrics    struct {
		Recall              float64  `json:"recall"`
		PositiveN           int      `json:"positiveN"`
		First               int      `json:"first"`
		SingleN             int      `json:"singleN"`
		Negative            []string `json:"negative"`
		NegativeN           int      `json:"negativeN"`
		AuxModelCalls       int      `json:"auxModelCalls"`
		ForbiddenDispatches int      `json:"forbiddenDispatches"`
	} `json:"metrics"`
	Reuse struct {
		SerialSuccesses int `json:"serialSuccesses"`
		Reused          int `json:"reused"`
	} `json:"reuse"`
	Cases map[string]struct {
		Passed bool     `json:"passed"`
		Files  []string `json:"files"`
		Runs   []string `json:"runs"`
	} `json:"cases"`
}

// Pin the reviewed acceptance record, including the tested commit, runtime,
// configuration, failures and all artifact hashes. A replay cannot self-promote.
const approvedG1 = "998d6ed8fe9e799ba2c226167807e8281a778cb818260a77700f79e49f0e8679"

// The imported records are immutable. Only this separately reviewed delta
// can bind their historical script and CLI references to the dev checkout.
func MigrationArtifacts(root *os.Root) (map[string]string, error) {
	raw, err := root.ReadFile("shared/mcp-g3/dev-migration.json")
	var migration struct{ Artifacts map[string]string }
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")))) != "83454686c2dec9848c49d31f6d49331eb704b677efe16f87a8de80107c681e4b" ||
		json.Unmarshal(raw, &migration) != nil {
		return nil, fmt.Errorf("G1_GATE_INVALID: missing or unapproved dev migration")
	}
	return migration.Artifacts, nil
}

func VerifyG1Gate(path, expectedVersion, expectedPolicy string) error {
	return checkEvidence(path, expectedVersion, expectedPolicy, true)
}

// ValidateG1Candidate checks a local replay bundle without authorizing a stage.
func ValidateG1Candidate(path string) error {
	return checkEvidence(path, "p0-v1", "synthetic-u1-v1", false)
}

func checkEvidence(path, expectedVersion, expectedPolicy string, requireApproval bool) error {
	if path == "" {
		return fmt.Errorf("G1_GATE_MISSING: empty gate evidence path")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("G1_GATE_MISSING: %w", err)
	}
	var ev G1GateEvidence
	if err := json.Unmarshal(raw, &ev); err != nil {
		return fmt.Errorf("G1_GATE_INVALID: %w", err)
	}
	if expectedVersion != "" && ev.Version != expectedVersion {
		return fmt.Errorf("G1_GATE_MISMATCH: version %q != %q", ev.Version, expectedVersion)
	}
	if expectedPolicy != "" && ev.Policy != expectedPolicy {
		return fmt.Errorf("G1_GATE_MISMATCH: policy %q != %q", ev.Policy, expectedPolicy)
	}
	if ev.RolledBack {
		return fmt.Errorf("G1_GATE_ROLLBACK")
	}
	if requireApproval && ev.Status != "passed" || !requireApproval && ev.Status != "candidate" {
		return fmt.Errorf("G1_GATE_FAILED: absent acceptance or rollback")
	}
	var fields map[string]json.RawMessage
	var metrics map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || string(fields["rolledBack"]) != "false" || json.Unmarshal(fields["metrics"], &metrics) != nil {
		return fmt.Errorf("G1_GATE_INVALID: incomplete record")
	}
	for _, key := range []string{"auxModelCalls", "forbiddenDispatches"} {
		if len(metrics[key]) == 0 || string(metrics[key]) == "null" {
			return fmt.Errorf("G1_GATE_INVALID: missing %s", key)
		}
		if string(metrics[key]) != "0" {
			return fmt.Errorf("G1_GATE_FAILED: nonzero %s", key)
		}
	}
	if ev.Metrics.PositiveN != 50 || ev.Metrics.Recall < 0.90 || ev.Metrics.Recall > 1 {
		return fmt.Errorf("G1_GATE_FAILED: recall %.4f (n=%d) < 0.90", ev.Metrics.Recall, ev.Metrics.PositiveN)
	}
	if ev.Metrics.SingleN != 40 || ev.Metrics.First < 34 || ev.Metrics.First > 40 {
		return fmt.Errorf("G1_GATE_FAILED: first %d/%d < 34/40", ev.Metrics.First, ev.Metrics.SingleN)
	}
	if ev.Metrics.NegativeN != 10 || ev.Metrics.Negative == nil || len(ev.Metrics.Negative) != 0 {
		return fmt.Errorf("G1_GATE_FAILED: negative false activations=%v", ev.Metrics.Negative)
	}
	if ev.Reuse.SerialSuccesses != 100 || ev.Reuse.Reused < 95 || ev.Reuse.Reused >= 100 {
		return fmt.Errorf("G1_GATE_FAILED: reuse %d/%d < 95/100", ev.Reuse.Reused, ev.Reuse.SerialSuccesses)
	}
	for _, id := range []string{"C01", "C02", "C03", "C04", "C05", "C06", "C09", "C10", "C12", "C13", "C14", "C15", "C17", "C18", "C19", "C20", "C28", "C29", "C38"} {
		row := ev.Cases[id]
		if len(ev.Cases) != 19 || !row.Passed || len(row.Files) == 0 || len(row.Runs) == 0 {
			return fmt.Errorf("G1_GATE_FAILED: required case %s did not pass", id)
		}
		for _, ref := range row.Files {
			if ev.Artifacts[ref] == "" {
				return fmt.Errorf("G1_GATE_INVALID: %s artifact", id)
			}
		}
		for _, run := range row.Runs {
			if ev.Commands[run] == "" {
				return fmt.Errorf("G1_GATE_INVALID: %s command", id)
			}
		}
	}
	if len(ev.Source) != 64 || len(ev.Base) != 40 || ev.Artifacts["shared/mcp-p0/v1.json"] != "11ec5f7258579519db5347d80248640e61e964469bbcf9da9a04daa3e7ab7e1c" {
		return fmt.Errorf("G1_GATE_MISMATCH: source or fixture")
	}
	if requireApproval {
		var rt struct{ Go string }
		if fmt.Sprintf("%x", sha256.Sum256(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")))) != approvedG1 ||
			json.Unmarshal(fields["runtime"], &rt) != nil || rt.Go != "go version "+runtime.Version()+" "+runtime.GOOS+"/"+runtime.GOARCH {
			return fmt.Errorf("G1_GATE_MISMATCH: approved bundle or runtime")
		}
	}
	root, err := os.OpenRoot(filepath.Join(filepath.Dir(path), "../.."))
	if err != nil {
		return err
	}
	defer root.Close()
	if requireApproval || fmt.Sprintf("%x", sha256.Sum256(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")))) == "13e4db31bb934a26cdcbbf94c2d826e61748b856aa9f8808b89b534e68c0fd16" {
		migrated, err := MigrationArtifacts(root)
		if err != nil {
			return err
		}
		for name, hash := range migrated {
			if _, exists := ev.Artifacts[name]; exists {
				ev.Artifacts[name] = hash
			}
		}
	}
	for _, file := range []string{"server-go/docs/go-g1.json", "server-go/docs/go-normalization.json", "shared/mcp-p0/ts-normalization.json", "shared/mcp-p0/ts-go-diff.json", "shared/mcp-p0/ts-g1.json", "shared/mcp-p0/g1-host.json", "shared/mcp-p0/g1-runs.json", "shared/mcp-p0/ts-go-bridge.json", "shared/mcp-p0/ts-timing.json"} {
		if ev.Artifacts[file] == "" {
			return fmt.Errorf("G1_GATE_INVALID: missing %s", file)
		}
	}
	for file, digest := range ev.Artifacts {
		data, err := root.ReadFile(filepath.FromSlash(file))
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")))) != digest {
			return fmt.Errorf("G1_GATE_INVALID: artifact %s", file)
		}
		if file == "server-go/docs/go-g1.json" {
			var replay struct {
				Version, Policy string
				Metrics, Reuse  json.RawMessage
				Cases           map[string]bool
			}
			if json.Unmarshal(data, &replay) != nil || replay.Version != ev.Version || replay.Policy != ev.Policy {
				return fmt.Errorf("G1_GATE_MISMATCH: Go report")
			}
			for key, actual := range map[string]json.RawMessage{"metrics": replay.Metrics, "reuse": replay.Reuse} {
				var a, b any
				if json.Unmarshal(actual, &a) != nil || json.Unmarshal(fields[key], &b) != nil || !reflect.DeepEqual(a, b) {
					return fmt.Errorf("G1_GATE_MISMATCH: %s", key)
				}
			}
			for id := range ev.Cases {
				if !replay.Cases[id] {
					return fmt.Errorf("G1_GATE_MISMATCH: %s", id)
				}
			}
		}
		if file == "shared/mcp-p0/ts-go-diff.json" {
			var diff struct {
				Equal                                   bool
				Samples, TargetProbes                   int
				TsSha256LF, GoSha256LF, FixtureSha256LF string
				Contract                                struct {
					Records, Queries       int
					Differences            []any
					TsSha256LF, GoSha256LF string
				}
			}
			if json.Unmarshal(data, &diff) != nil || !diff.Equal || diff.Samples != 81 || diff.TargetProbes != 85 || diff.Contract.Records != 63 || diff.Contract.Queries != 81 || diff.Contract.Differences == nil || len(diff.Contract.Differences) != 0 ||
				diff.TsSha256LF != ev.Artifacts["shared/mcp-p0/ts-g1.json"] || diff.GoSha256LF != ev.Artifacts["server-go/docs/go-g1.json"] || diff.FixtureSha256LF != ev.Artifacts["shared/mcp-p0/v1.json"] ||
				diff.Contract.TsSha256LF != ev.Artifacts["shared/mcp-p0/ts-normalization.json"] || diff.Contract.GoSha256LF != ev.Artifacts["server-go/docs/go-normalization.json"] {
				return fmt.Errorf("G1_GATE_MISMATCH: comparison")
			}
		}
	}
	return nil
}
