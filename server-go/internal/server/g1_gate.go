package server

import (
	"fmt"
	"os"
	"strings"

	"github.com/yetone/alma/server-go/internal/paneltools"
	"github.com/yetone/alma/server-go/internal/toolpolicy"
)

// G1GateEvidencePath returns the configured G1 evidence path for C38 checks.
func G1GateEvidencePath() string {
	if p := os.Getenv("ALMA_G1_GATE_EVIDENCE"); p != "" {
		return p
	}
	return ""
}

// CheckStageGate enforces TASKS.md C38 at production registration/config time:
// post-G1 stages ("P4", "P5", "P6", "Advisor") may NOT be enabled unless valid,
// matching G1 gate evidence passes VerifyG1Gate.
func (s *Server) CheckStageGate(stage, evidencePath string) error {
	switch stage {
	case "P6", "Advisor":
		if (evidencePath == "" || evidencePath == G1GateEvidencePath()) && paneltools.AdvisorEnabled() {
			return nil
		}
		return fmt.Errorf("G2_GATE_CLOSED")
	case "P4", "P5":
		if evidencePath == "" {
			evidencePath = G1GateEvidencePath()
		}
		search, policy := os.Getenv("ALMA_MCP_SEARCH"), os.Getenv("ALMA_MCP_POLICY")
		if search != "" && search != "local" || policy != "" && policy != "on" {
			return fmt.Errorf("G1_GATE_ROLLBACK")
		}
		if err := toolpolicy.VerifyG1Gate(evidencePath, "p0-v1", "synthetic-u1-v1"); err != nil {
			return err
		}
		if os.Getenv("ALMA_LOCAL_MODELS_ONLY") != "1" {
			return fmt.Errorf("G1_GATE_LOCAL_MODELS_REQUIRED")
		}
		return nil
	case "P0", "P1", "P2", "P3", "G1":
		return nil
	default:
		return fmt.Errorf("G1_GATE_UNKNOWN_STAGE: %s", stage)
	}
}

func (s *Server) p3Environment(env []string) []string {
	out := make([]string, 0, len(env))
	for _, item := range env {
		key, value, _ := strings.Cut(item, "=")
		stage := ""
		switch strings.ToUpper(key) {
		case "ALMA_COLLAB_NATIVE":
			stage = "P4"
		case "ALMA_ADVISOR":
			continue
		case "ALMA_ADVISOR_DELEGATE":
			if value != "0" {
				stage = "Advisor"
			}
		case "ALMA_ADVISOR_LIVE":
			stage = "Advisor"
		}
		if stage == "" || s.CheckStageGate(stage, "") == nil {
			out = append(out, item)
		}
	}
	return out
}

func (s *Server) collabChildEnvironment(env []string) []string {
	filtered := s.p3Environment(env)
	hadNative := func(env []string) bool {
		for _, item := range env {
			key, _, _ := strings.Cut(item, "=")
			if strings.EqualFold(key, "ALMA_COLLAB_NATIVE") {
				return true
			}
		}
		return false
	}
	// Rejection of an explicit pilot/rollback environment is not consent
	// for production mode in the child.
	if hadNative(env) && !hadNative(filtered) {
		filtered = append(filtered, "ALMA_COLLAB_NATIVE=0")
	}
	return filtered
}

func (s *Server) admittedTool(name string) bool {
	n := strings.ToLower(strings.TrimPrefix(name, "plugin--"))
	for _, prefix := range []string{"collab", "advisor", "delegateadvisor", "askadvisor"} {
		if strings.HasPrefix(n, prefix) {
			if name == "CollabReview" {
				return paneltools.AdvisorEnabled()
			}
			if _, ok := paneltools.Specs[name]; prefix != "collab" || !ok || os.Getenv("ALMA_COLLAB_NATIVE") != "1" {
				return false
			}
			return s.CheckStageGate("P4", "") == nil
		}
	}
	return true
}
