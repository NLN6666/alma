export const COLLAB_DELIVERY_SCHEMA_VERSION = 1 as const

export const COLLAB_DELIVERY_MODES = ['Manual', 'Agent'] as const
export type CollabDeliveryMode = (typeof COLLAB_DELIVERY_MODES)[number]

export const COLLAB_DELIVERY_TIMINGS = ['ChecksPassed', 'Merged', 'Deployed', 'DeliverableReady'] as const
export type CollabDeliveryTiming = (typeof COLLAB_DELIVERY_TIMINGS)[number]

export const COLLAB_DELIVERY_CHECK_MODES = ['Required', 'NoCI'] as const
export type CollabDeliveryCheckMode = (typeof COLLAB_DELIVERY_CHECK_MODES)[number]

export const COLLAB_ALLOWED_AGENT_ACTIONS = [
  'read_context',
  'call_model',
  'edit_local',
  'run_tests',
  'git_commit',
  'git_push',
  'create_or_reuse_pr',
  'upload_files',
  'submit_review',
  'revise_on_ci',
  'revise_on_rejection',
] as const
export type CollabAgentAction = (typeof COLLAB_ALLOWED_AGENT_ACTIONS)[number]

export const COLLAB_EXECUTION_STATES = [
  'WaitingAuthorization',
  'Claimed',
  'Preparing',
  'Developing',
  'Testing',
  'Publishing',
  'WaitingCI',
  'WaitingMerge',
  'WaitingDeployment',
  'Submitting',
  'WaitingReview',
  'Revising',
  'Completed',
  'Paused',
  'Revoked',
] as const
export type CollabExecutionState = (typeof COLLAB_EXECUTION_STATES)[number]

export interface CollabRequiredPullSlot {
  slotId: string
  label: string
}

export interface CollabDeliveryPolicy {
  mode: string
  policyVersion: string
  assignmentVersion: string
  dispatcherId: string | null
  executorMemberId: string | null
  deliverable: string
  timing: string
  acceptanceCriteria: string[]
  allowedActions: string[]
  observeAfterApproval: boolean
  bindingId: string | null
  instanceId: string | null
  repositoryId: string | null
  targetBranch: string | null
  requiredPullSlots: CollabRequiredPullSlot[]
  checkMode: string
  requiredChecks: string[]
  noCiReason: string | null
  environmentId: string | null
  conflictHandlerId: string | null
  pausedForExternalConflict: boolean
  externalRuleStatus: string
  updatedAt: string | null
}

export interface CollabDeliveryErrorEnvelope {
  schemaVersion: number
  ok: false
  code: string
  requestId: string
  retryable: boolean
  blockedReasons: string[]
  currentVersion?: string | null
  retryAfterSeconds?: number | null
}

export interface CollabDeliveryPolicyEnvelope {
  schemaVersion: number
  projectId?: string
  taskId?: string
  executionEnabled?: boolean
  policy?: Partial<CollabDeliveryPolicy>
  state?: string
}

export interface CollabAdaptedDeliveryResult {
  automationDisabled: boolean
  fallbackManual: boolean
  reason: string | null
}

export interface CollabReadyAssignmentCandidate {
  projectId: string
  taskId: string
  taskVersion: string
  policyVersion: string
  assignmentVersion: string
  deliverable: string
  timing: string
}

export interface CollabReadyAssignmentPage {
  schemaVersion: number
  items: CollabReadyAssignmentCandidate[]
  nextCursor: string | null
}

export interface CollabExecutionView {
  executionId: string
  executionCycle: string
  executionVersion: string
  taskVersion: string
  policyVersion: string
  assignmentVersion: string
  memberId: string
  agentId: string
  deviceId: string
  leaseGeneration: string
  leaseExpiresAt: string
  state: string
  revisionRound: number
  revisionLimit: number
  lastAction: string | null
  blockedReasons: string[]
  lastVerifiedAt: string
  humanTakenOver?: boolean
  usedModelRequests?: number
  usedTotalTokens?: string
  usedCostUsdMicros?: string
}

export interface CollabExecutionPull {
  pullBindingId: string
  slotId: string
  instanceId: string
  repositoryId: string
  number: string
  sourceBranch: string
  targetBranch: string
  headSha: string
  state: string
  createdBy: string
  source: string
  required: boolean
  repairsSubmissionId?: string | null
}

export interface CollabCheckRun {
  provider: string
  checkKey: string
  headSha: string
  runId: string
  attempt: number
  result: string
  url: string
  observedAt: string
}

export interface CollabTestRunEvidence {
  snapshotSha: string
  commandId: string
  result: string
  url?: string | null
}

export interface CollabMergeEvidence {
  pullBindingId: string
  targetBranch: string
  mergedAt: string
  mergeResultSha: string
  url: string
}

export interface CollabDeploymentEvidence {
  provider: string
  deploymentId: string
  environmentId: string
  result: string
  artifactId: string
  sourceShas: string[]
  url: string
  observedAt: string
}

export interface CollabDeliveryEvidence {
  evidenceId: string
  evidenceVersion: string
  digest: string
  policyVersion: string
  executionId: string
  executionCycle: string
  revisionRound: number
  pulls: CollabExecutionPull[]
  checks: CollabCheckRun[]
  merges: CollabMergeEvidence[]
  deployments: CollabDeploymentEvidence[]
  tests: CollabTestRunEvidence[]
  deliverableRefs: string[]
  verifiedAt: string
  complete: boolean
  blockedReasons: string[]
}

export interface CollabFrozenEvidenceDiffItem {
  field: string
  frozenValue: string
  liveValue: string
}

export interface CollabFrozenEvidenceDiffView {
  submissionId: string
  frozenEvidenceId: string
  frozenDigest: string
  invalidated: boolean
  invalidatedAt: string | null
  invalidationReasons: string[]
  items: CollabFrozenEvidenceDiffItem[]
}

export interface CollabDeliveryEvidenceResponse {
  schemaVersion: number
  current: CollabDeliveryEvidence | null
  frozen: CollabDeliveryEvidence | null
  diff: CollabFrozenEvidenceDiffView | null
  serverTime: string
  postApprovalWarnings?: string[]
}

export interface CollabSubmissionReceipt {
  submissionId: string
  taskVersion: string
  executionId: string
  executionCycle: string
  revisionRound: number
  evidenceId: string
  digest: string
  submittedAt: string
}

export interface CollabRevisionAttachment {
  fileId: string
  name: string
  size: number
}

export interface CollabRevisionChecklistItem {
  itemId: string
  source: string
  summary: string
  required: boolean
}

export interface CollabRevisionAttempt {
  round: number
  triggerType: string
  triggerKey: string
  submissionId: string | null
  pullBindingId: string | null
  headSha: string | null
  runId: string | null
  attempt: number | null
  failureCategory: string
  reason: string
  createdAt: string
}

export interface CollabRevisionRequest {
  schemaVersion: number
  executionId: string
  submissionId: string
  executionCycle: string
  triggerType: string
  reason: string
  revisionRoundBefore: number
  revisionRoundAfter: number
  revisionLimit?: number
  verdict?: string
  reviewAttachments?: CollabRevisionAttachment[] | null
  submissionAttachments?: CollabRevisionAttachment[] | null
  pulls?: CollabExecutionPull[] | null
  diff?: CollabFrozenEvidenceDiffView | null
  checklist?: CollabRevisionChecklistItem[] | null
  anyPullAlreadyMerged?: boolean
}

export interface CollabStartedExecutionRevision {
  operationId: string
  execution: CollabExecutionView
  revisionRound: number
  deduplicated: boolean
  serverTime: string
}

export interface CollabExecutionAuditEntry {
  seq: string
  eventType: string
  actorKind: string
  summary: string | null
  revisionRound: number | null
  occurredAt: string
}

export interface CollabExecutionProcessAudit {
  schemaVersion: number
  projectId: string
  taskId: string
  execution: CollabExecutionView | null
  grantSummary: unknown | null
  revisions: CollabRevisionAttempt[]
  frozenSnapshots: CollabDeliveryEvidence[]
  auditEntries: CollabExecutionAuditEntry[]
  postApprovalWarnings: string[]
  mermaidFlow: string
  serverTime: string
}
