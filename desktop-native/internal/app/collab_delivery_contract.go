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

type readyAssignmentCandidate struct {
	ProjectID         string      `json:"projectId"`
	TaskID            string      `json:"taskId"`
	TaskVersion       json.Number `json:"taskVersion"`
	PolicyVersion     json.Number `json:"policyVersion"`
	AssignmentVersion json.Number `json:"assignmentVersion"`
	Deliverable       string      `json:"deliverable"`
	Timing            string      `json:"timing"`
}

type readyAssignmentPage struct {
	SchemaVersion int                        `json:"schemaVersion"`
	Items         []readyAssignmentCandidate `json:"items"`
	NextCursor    *string                    `json:"nextCursor"`
}

type executionViewPayload struct {
	ExecutionID       string      `json:"executionId"`
	ExecutionCycle    json.Number `json:"executionCycle"`
	ExecutionVersion  json.Number `json:"executionVersion"`
	TaskVersion       json.Number `json:"taskVersion"`
	PolicyVersion     json.Number `json:"policyVersion"`
	AssignmentVersion json.Number `json:"assignmentVersion"`
	MemberID          string      `json:"memberId"`
	AgentID           string      `json:"agentId"`
	DeviceID          string      `json:"deviceId"`
	LeaseGeneration   json.Number `json:"leaseGeneration"`
	LeaseExpiresAt    string      `json:"leaseExpiresAt"`
	State             string      `json:"state"`
	RevisionRound     int         `json:"revisionRound"`
	RevisionLimit     int         `json:"revisionLimit"`
	LastAction        *string     `json:"lastAction"`
	BlockedReasons    []string    `json:"blockedReasons"`
	LastVerifiedAt    string      `json:"lastVerifiedAt"`
	HumanTakenOver    bool        `json:"humanTakenOver"`
	UsedModelRequests int         `json:"usedModelRequests"`
	UsedTotalTokens   json.Number `json:"usedTotalTokens"`
	UsedCostUSDMicros json.Number `json:"usedCostUsdMicros"`
}

type executionPullPayload struct {
	PullBindingID       string      `json:"pullBindingId"`
	SlotID              string      `json:"slotId"`
	InstanceID          string      `json:"instanceId"`
	RepositoryID        json.Number `json:"repositoryId"`
	Number              json.Number `json:"number"`
	SourceBranch        string      `json:"sourceBranch"`
	TargetBranch        string      `json:"targetBranch"`
	HeadSHA             string      `json:"headSha"`
	State               string      `json:"state"`
	CreatedBy           string      `json:"createdBy"`
	Source              string      `json:"source"`
	Required            bool        `json:"required"`
	RepairsSubmissionID *string     `json:"repairsSubmissionId"`
}

type taskExecutionDetailPayload struct {
	SchemaVersion         int                    `json:"schemaVersion"`
	ProjectID             string                 `json:"projectId"`
	TaskID                string                 `json:"taskId"`
	TaskVersion           json.Number            `json:"taskVersion"`
	TaskState             string                 `json:"taskState"`
	CurrentExecutionCycle json.Number            `json:"currentExecutionCycle"`
	Execution             *executionViewPayload  `json:"execution"`
	Pulls                 []executionPullPayload `json:"pulls"`
	ServerTime            string                 `json:"serverTime"`
}

type checkRunPayload struct {
	Provider   string      `json:"provider"`
	CheckKey   string      `json:"checkKey"`
	HeadSHA    string      `json:"headSha"`
	RunID      json.Number `json:"runId"`
	Attempt    int         `json:"attempt"`
	Result     string      `json:"result"`
	URL        string      `json:"url"`
	ObservedAt string      `json:"observedAt"`
}

type testRunEvidencePayload struct {
	SnapshotSHA string  `json:"snapshotSha"`
	CommandID   string  `json:"commandId"`
	Result      string  `json:"result"`
	URL         *string `json:"url,omitempty"`
}

type mergeEvidencePayload struct {
	PullBindingID  string `json:"pullBindingId"`
	TargetBranch   string `json:"targetBranch"`
	MergedAt       string `json:"mergedAt"`
	MergeResultSHA string `json:"mergeResultSha"`
	URL            string `json:"url"`
}

type deploymentEvidencePayload struct {
	Provider      string   `json:"provider"`
	DeploymentID  string   `json:"deploymentId"`
	EnvironmentID string   `json:"environmentId"`
	Result        string   `json:"result"`
	ArtifactID    string   `json:"artifactId"`
	SourceShas    []string `json:"sourceShas"`
	URL           string   `json:"url"`
	ObservedAt    string   `json:"observedAt"`
}

type deliveryEvidencePayload struct {
	EvidenceID      string                      `json:"evidenceId"`
	EvidenceVersion json.Number                 `json:"evidenceVersion"`
	Digest          string                      `json:"digest"`
	PolicyVersion   json.Number                 `json:"policyVersion"`
	ExecutionID     string                      `json:"executionId"`
	ExecutionCycle  json.Number                 `json:"executionCycle"`
	RevisionRound   int                         `json:"revisionRound"`
	Pulls           []executionPullPayload      `json:"pulls"`
	Checks          []checkRunPayload           `json:"checks"`
	Merges          []mergeEvidencePayload      `json:"merges"`
	Deployments     []deploymentEvidencePayload `json:"deployments"`
	Tests           []testRunEvidencePayload    `json:"tests"`
	DeliverableRefs []string                    `json:"deliverableRefs"`
	VerifiedAt      string                      `json:"verifiedAt"`
	Complete        bool                        `json:"complete"`
	BlockedReasons  []string                    `json:"blockedReasons"`
}

type frozenEvidenceDiffItemPayload struct {
	Field       string `json:"field"`
	FrozenValue string `json:"frozenValue"`
	LiveValue   string `json:"liveValue"`
}

type frozenEvidenceDiffPayload struct {
	SubmissionID        string                          `json:"submissionId"`
	FrozenEvidenceID    string                          `json:"frozenEvidenceId"`
	FrozenDigest        string                          `json:"frozenDigest"`
	Invalidated         bool                            `json:"invalidated"`
	InvalidatedAt       *string                         `json:"invalidatedAt"`
	InvalidationReasons []string                        `json:"invalidationReasons"`
	Items               []frozenEvidenceDiffItemPayload `json:"items"`
}

type deliveryEvidenceResponsePayload struct {
	SchemaVersion        int                        `json:"schemaVersion"`
	Current              *deliveryEvidencePayload   `json:"current"`
	Frozen               *deliveryEvidencePayload   `json:"frozen"`
	Diff                 *frozenEvidenceDiffPayload `json:"diff"`
	ServerTime           string                     `json:"serverTime"`
	PostApprovalWarnings []string                   `json:"postApprovalWarnings"`
}

type revisionAttachmentPayload struct {
	FileID string      `json:"fileId"`
	Name   string      `json:"name"`
	Size   json.Number `json:"size"`
}

type revisionChecklistItemPayload struct {
	ItemID   string `json:"itemId"`
	Source   string `json:"source"`
	Summary  string `json:"summary"`
	Required bool   `json:"required"`
}

type revisionAttemptPayload struct {
	Round           int          `json:"round"`
	TriggerType     string       `json:"triggerType"`
	TriggerKey      string       `json:"triggerKey"`
	SubmissionID    *string      `json:"submissionId"`
	PullBindingID   *string      `json:"pullBindingId"`
	HeadSHA         *string      `json:"headSha"`
	RunID           *json.Number `json:"runId"`
	Attempt         *int         `json:"attempt"`
	FailureCategory string       `json:"failureCategory"`
	Reason          string       `json:"reason"`
	CreatedAt       string       `json:"createdAt"`
}

type revisionRequestPayload struct {
	SchemaVersion         int                            `json:"schemaVersion"`
	ExecutionID           string                         `json:"executionId"`
	SubmissionID          string                         `json:"submissionId"`
	ExecutionCycle        json.Number                    `json:"executionCycle"`
	TriggerType           string                         `json:"triggerType"`
	Reason                string                         `json:"reason"`
	RevisionRoundBefore   int                            `json:"revisionRoundBefore"`
	RevisionRoundAfter    int                            `json:"revisionRoundAfter"`
	RevisionLimit         int                            `json:"revisionLimit"`
	Verdict               string                         `json:"verdict"`
	ReviewAttachments     []revisionAttachmentPayload    `json:"reviewAttachments"`
	SubmissionAttachments []revisionAttachmentPayload    `json:"submissionAttachments"`
	Pulls                 []executionPullPayload         `json:"pulls"`
	Diff                  *frozenEvidenceDiffPayload     `json:"diff"`
	Checklist             []revisionChecklistItemPayload `json:"checklist"`
	AnyPullAlreadyMerged  bool                           `json:"anyPullAlreadyMerged"`
}

type startedExecutionRevisionPayload struct {
	OperationID   string               `json:"operationId"`
	Execution     executionViewPayload `json:"execution"`
	RevisionRound int                  `json:"revisionRound"`
	Deduplicated  bool                 `json:"deduplicated"`
	ServerTime    string               `json:"serverTime"`
}

type executionAuditEntryPayload struct {
	Seq           json.Number `json:"seq"`
	EventType     string      `json:"eventType"`
	ActorKind     string      `json:"actorKind"`
	Summary       *string     `json:"summary"`
	RevisionRound *int        `json:"revisionRound"`
	OccurredAt    string      `json:"occurredAt"`
}

type executionProcessAuditPayload struct {
	SchemaVersion        int                          `json:"schemaVersion"`
	ProjectID            string                       `json:"projectId"`
	TaskID               string                       `json:"taskId"`
	Execution            *executionViewPayload        `json:"execution"`
	Revisions            []revisionAttemptPayload     `json:"revisions"`
	FrozenSnapshots      []deliveryEvidencePayload    `json:"frozenSnapshots"`
	AuditEntries         []executionAuditEntryPayload `json:"auditEntries"`
	PostApprovalWarnings []string                     `json:"postApprovalWarnings"`
	MermaidFlow          string                       `json:"mermaidFlow"`
	ServerTime           string                       `json:"serverTime"`
}

type submissionReceiptPayload struct {
	SubmissionID   string      `json:"submissionId"`
	TaskVersion    json.Number `json:"taskVersion"`
	ExecutionID    string      `json:"executionId"`
	ExecutionCycle json.Number `json:"executionCycle"`
	RevisionRound  int         `json:"revisionRound"`
	EvidenceID     string      `json:"evidenceId"`
	Digest         string      `json:"digest"`
	SubmittedAt    string      `json:"submittedAt"`
}

type claimedTaskExecutionPayload struct {
	OperationID string               `json:"operationId"`
	Execution   executionViewPayload `json:"execution"`
	ServerTime  string               `json:"serverTime"`
}

type updatedTaskExecutionPayload struct {
	OperationID string               `json:"operationId"`
	Execution   executionViewPayload `json:"execution"`
	ServerTime  string               `json:"serverTime"`
}

type boundExecutionPullPayload struct {
	OperationID      string               `json:"operationId"`
	Pull             executionPullPayload `json:"pull"`
	ExecutionVersion json.Number          `json:"executionVersion"`
	State            string               `json:"state"`
	ServerTime       string               `json:"serverTime"`
}

type submittedTaskExecutionPayload struct {
	OperationID      string                   `json:"operationId"`
	Receipt          submissionReceiptPayload `json:"receipt"`
	ExecutionVersion json.Number              `json:"executionVersion"`
	State            string                   `json:"state"`
	ServerTime       string                   `json:"serverTime"`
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
