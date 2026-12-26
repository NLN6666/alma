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
