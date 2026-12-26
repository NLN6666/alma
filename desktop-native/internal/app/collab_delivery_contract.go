package app

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const deliveryContractSchemaVersion = 1

var deliveryKnownModes = []string{"Manual", "Agent"}
var deliveryKnownTimings = []string{"ChecksPassed", "Merged", "Deployed", "DeliverableReady"}
var deliveryKnownCheckModes = []string{"Required", "NoCI"}
var deliveryKnownActions = []string{
	"read_context",
	"call_model",
	"edit_local",
	"run_tests",
	"git_commit",
	"git_push",
	"create_or_reuse_pr",
	"upload_files",
	"submit_review",
	"revise_on_ci",
	"revise_on_rejection",
}
var deliveryKnownStates = []string{
	"WaitingAuthorization", "Claimed", "Preparing", "Developing", "Testing",
	"Publishing", "WaitingCI", "WaitingMerge", "WaitingDeployment",
	"Submitting", "WaitingReview", "Revising", "Completed", "Paused", "Revoked",
}

type deliveryPolicyPayload struct {
	Mode                      string                   `json:"mode"`
	PolicyVersion             json.Number              `json:"policyVersion"`
	AssignmentVersion         json.Number              `json:"assignmentVersion"`
	DispatcherID              *string                  `json:"dispatcherId"`
	ExecutorMemberID          *string                  `json:"executorMemberId"`
	Deliverable               string                   `json:"deliverable"`
	Timing                    string                   `json:"timing"`
	AcceptanceCriteria        []string                 `json:"acceptanceCriteria"`
	AllowedActions            []string                 `json:"allowedActions"`
	ObserveAfterApproval      bool                     `json:"observeAfterApproval"`
	BindingID                 *string                  `json:"bindingId"`
	InstanceID                *string                  `json:"instanceId"`
	RepositoryID              *json.Number             `json:"repositoryId"`
	TargetBranch              *string                  `json:"targetBranch"`
	RequiredPullSlots         []map[string]string      `json:"requiredPullSlots"`
	CheckMode                 string                   `json:"checkMode"`
	RequiredChecks            []string                 `json:"requiredChecks"`
	NoCiReason                *string                  `json:"noCiReason"`
	EnvironmentID             *string                  `json:"environmentId"`
	ConflictHandlerID         *string                  `json:"conflictHandlerId"`
	PausedForExternalConflict bool                     `json:"pausedForExternalConflict"`
	ExternalRuleStatus        string                   `json:"externalRuleStatus"`
	UpdatedAt                 *string                  `json:"updatedAt"`
}

type deliveryBoundGrantPayload struct {
	GrantID                string       `json:"grantId"`
	GrantVersion           json.Number  `json:"grantVersion"`
	MemberID               string       `json:"memberId"`
	AgentID                string       `json:"agentId"`
	DeviceID               string       `json:"deviceId"`
	AllowedDispatcherIDs   []string     `json:"allowedDispatcherIds"`
	AllowedActions         []string     `json:"allowedActions"`
	RevisionLimit          int          `json:"revisionLimit"`
	BoundPolicyVersion     *json.Number `json:"boundPolicyVersion"`
	BoundAssignmentVersion *json.Number `json:"boundAssignmentVersion"`
	BoundExecutionCycle    *json.Number `json:"boundExecutionCycle"`
	BoundDeliverable       *string      `json:"boundDeliverable"`
	BoundBindingID         *string      `json:"boundBindingId"`
	BoundRepositoryID      *json.Number `json:"boundRepositoryId"`
	BoundTargetBranch      *string      `json:"boundTargetBranch"`
	ExpiresAt              string       `json:"expiresAt"`
	RevokedAt              *string      `json:"revokedAt"`
	Status                 string       `json:"status"`
	InvalidReasons         []string     `json:"invalidReasons"`
}

type deliveryDownstreamNode struct {
	NodeID                string   `json:"nodeId"`
	Title                 string   `json:"title"`
	Threshold             string   `json:"threshold"`
	EffectiveJoin         string   `json:"effectiveJoin"`
	EffectiveOpenAt       *string  `json:"effectiveOpenAt"`
	ManualReleaseRequired bool     `json:"manualReleaseRequired"`
	ManualReleased        bool     `json:"manualReleased"`
	Classification        string   `json:"classification"`
	BlockingGates         []string `json:"blockingGates"`
}

type deliveryPolicyEnvelope struct {
	SchemaVersion     int                        `json:"schemaVersion"`
	ProjectID         string                     `json:"projectId"`
	TaskID            string                     `json:"taskId"`
	TaskVersion       json.Number                `json:"taskVersion"`
	AssignmentVersion json.Number                `json:"assignmentVersion"`
	Deliverable       string                     `json:"deliverable"`
	ExecutionEnabled  bool                       `json:"executionEnabled"`
	Policy            *deliveryPolicyPayload     `json:"policy"`
	DownstreamImpact  []deliveryDownstreamNode   `json:"downstreamImpact"`
	ActiveGrant       *deliveryBoundGrantPayload `json:"activeGrant"`
	BoundRepository   *string                    `json:"boundRepository"`
	BindingID         *string                    `json:"bindingId"`
	RepositoryID      *json.Number               `json:"repositoryId"`
	InstanceID        *string                    `json:"instanceId"`
	State             string                     `json:"state,omitempty"`
}

type deliveryErrorEnvelope struct {
	SchemaVersion  int      `json:"schemaVersion"`
	OK             bool     `json:"ok"`
	Code           string   `json:"code"`
	RequestID      string   `json:"requestId"`
	Retryable      bool     `json:"retryable"`
	BlockedReasons []string `json:"blockedReasons"`
}

type operationResultPayload struct {
	SchemaVersion int    `json:"schemaVersion"`
	OperationID   string `json:"operationId"`
	OperationType string `json:"operationType"`
	Status        string `json:"status"`
	ResultJSON    string `json:"resultJson"`
	ServerTime    string `json:"serverTime"`
}

type deliveryAdaptOutcome struct {
	AutomationDisabled bool
	FallbackManual     bool
	Reason             string
}

func adaptDeliveryEnvelope(env deliveryPolicyEnvelope) deliveryAdaptOutcome {
	if env.SchemaVersion != deliveryContractSchemaVersion {
		return deliveryAdaptOutcome{AutomationDisabled: true, FallbackManual: true, Reason: "unsupported_schema_version"}
	}
	if env.State != "" && !slices.Contains(deliveryKnownStates, env.State) {
		return deliveryAdaptOutcome{AutomationDisabled: true, FallbackManual: true, Reason: "unknown_execution_state"}
	}
	if env.Policy != nil {
		if env.Policy.Mode != "" && !slices.Contains(deliveryKnownModes, env.Policy.Mode) {
			return deliveryAdaptOutcome{AutomationDisabled: true, FallbackManual: true, Reason: "unknown_delivery_mode"}
		}
		if env.Policy.Timing != "" && !slices.Contains(deliveryKnownTimings, env.Policy.Timing) {
			return deliveryAdaptOutcome{AutomationDisabled: true, FallbackManual: true, Reason: "unknown_delivery_timing"}
		}
		if env.Policy.CheckMode != "" && !slices.Contains(deliveryKnownCheckModes, env.Policy.CheckMode) {
			return deliveryAdaptOutcome{AutomationDisabled: true, FallbackManual: true, Reason: "unknown_check_mode"}
		}
		for _, a := range env.Policy.AllowedActions {
			if !slices.Contains(deliveryKnownActions, a) {
				return deliveryAdaptOutcome{AutomationDisabled: true, FallbackManual: true, Reason: "unknown_agent_action"}
			}
		}
	}
	return deliveryAdaptOutcome{}
}

func parseDeliveryErrorText(text string) (deliveryErrorEnvelope, bool) {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		var env deliveryErrorEnvelope
		if json.Unmarshal([]byte(trimmed), &env) == nil && env.Code != "" {
			return env, true
		}
	}
	code, _, _ := strings.Cut(trimmed, ":")
	code = strings.TrimSpace(code)
	if code != "" && len(code) <= 64 && strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789") == "" {
		return deliveryErrorEnvelope{SchemaVersion: deliveryContractSchemaVersion, OK: false, Code: code}, true
	}
	return deliveryErrorEnvelope{}, false
}

func deliveryDigestOf(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func ptrStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func ptrNumStr(p *json.Number) string {
	if p == nil {
		return ""
	}
	return p.String()
}
