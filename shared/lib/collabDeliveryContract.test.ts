import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import {
  adaptDeliveryPolicyEnvelope,
  canonicalizeDeliveryJson,
  isDecimalInt64String,
} from './collabDeliveryContract'

interface FixtureCase {
  id: string
  operation: string
  request?: Record<string, unknown>
  response?: Record<string, unknown>
  scenarios?: Record<string, { error?: { code: string }; response?: { pausedForExternalConflict: boolean } }>
  bindRequest?: { boundRepositoryId: string }
  mismatchError?: { code: string }
  invalidatedGrant?: { status: string }
  error?: { code: string; retryable: boolean }
  winner?: { leaseGeneration: string }
  loserError?: { code: string }
  staleRenewError?: { code: string }
  operationResult?: { status: string }
  revisionRequest?: { triggerType: string; revisionRoundAfter: number; deduplicatedReplayRound: number }
  evidenceChangedError?: { code: string }
  reviewStaleError?: { code: string }
  unknownSchemaEnvelope?: unknown
  unknownEnumEnvelope?: unknown
  expect: Record<string, unknown>
}

const fixturePath = resolve(import.meta.dirname, '__fixtures__/collabAutomatedDelivery.v1.cases.json')
const fixture = JSON.parse(readFileSync(fixturePath, 'utf8')) as { schemaVersion: number; cases: FixtureCase[] }

describe('collabAutomatedDelivery v1 shared contract fixture', () => {
  it('validates all 11 shared cases without 64-bit truncation', () => {
    expect(fixture.schemaVersion).toBe(1)
    expect(fixture.cases).toHaveLength(11)

    const byId = new Map(fixture.cases.map(item => [item.id, item]))

    const c01Manual = byId.get('c01_manual_default_and_hidden_downstream')!
    const manualAdapted = adaptDeliveryPolicyEnvelope(c01Manual.response)
    expect(manualAdapted.automationDisabled).toBe(false)
    expect(c01Manual.response?.executionEnabled).toBe(false)
    const impact = (c01Manual.response?.downstreamImpact as Array<{ classification: string; nodeId: string }>) ?? []
    expect(impact.filter(n => n.classification === 'DefinitelyUnlocked')).toHaveLength(1)
    expect(impact.filter(n => n.classification === 'PotentiallyAffected')).toHaveLength(1)
    const forbidden = (c01Manual.response?.hiddenDownstreamLeakCheck as { forbiddenNodeId: string }).forbiddenNodeId
    expect(impact.some(n => n.nodeId === forbidden)).toBe(false)

    const c01Valid = byId.get('c01_agent_checks_passed_valid')!
    expect(adaptDeliveryPolicyEnvelope({ schemaVersion: 1, policy: c01Valid.request?.policy }).automationDisabled).toBe(false)
    expect(isDecimalInt64String((c01Valid.response as { policyVersion: string }).policyVersion)).toBe(true)

    const c01Merged = byId.get('c01_merged_circular_conflict_and_unverified_rule')!
    expect(c01Merged.scenarios?.requiresApprovalBeforeMerge?.error?.code).toBe('POLICY_CONFLICT')
    expect(c01Merged.scenarios?.unverifiedWithoutHandler?.error?.code).toBe('POLICY_CONFLICT')
    expect(c01Merged.scenarios?.unverifiedWithHandler?.response?.pausedForExternalConflict).toBe(true)

    const grantCase = byId.get('ad1_grant_bind_revoke_and_operation_mismatch')!
    expect(isDecimalInt64String(grantCase.bindRequest?.boundRepositoryId)).toBe(true)
    expect(grantCase.bindRequest?.boundRepositoryId).toBe('9007199254740993')
    expect(grantCase.mismatchError?.code).toBe('OPERATION_MISMATCH')
    expect(grantCase.invalidatedGrant?.status).toBe('Invalidated')

    const closed = byId.get('ad1_execution_entry_closed')!
    expect(closed.error?.code).toBe('EXECUTION_DISABLED')
    expect(closed.error?.retryable).toBe(false)

    const dual = byId.get('ad0_dual_device_preemption_and_stale_lease')!
    expect(dual.winner?.leaseGeneration).toBe('1')
    expect(dual.loserError?.code).toBe('EXECUTION_TAKEN')
    expect(dual.staleRenewError?.code).toBe('LEASE_STALE')

    const replay = byId.get('ad0_unknown_result_and_formal_rejection')!
    expect(replay.operationResult?.status).toBe('Succeeded')
    expect(replay.revisionRequest?.revisionRoundAfter).toBe(1)
    expect(replay.revisionRequest?.deduplicatedReplayRound).toBe(1)

    const downgrade = byId.get('ad0_evidence_invalidation_and_unknown_enum_downgrade')!
    expect(downgrade.evidenceChangedError?.code).toBe('EVIDENCE_CHANGED')
    expect(downgrade.reviewStaleError?.code).toBe('REVIEW_EVIDENCE_CHANGED')
    expect(adaptDeliveryPolicyEnvelope(downgrade.unknownSchemaEnvelope)).toEqual({
      automationDisabled: true,
      fallbackManual: true,
      reason: 'unsupported_schema_version',
    })
    expect(adaptDeliveryPolicyEnvelope(downgrade.unknownEnumEnvelope)).toEqual({
      automationDisabled: true,
      fallbackManual: true,
      reason: 'unknown_delivery_timing',
    })

    const readyCase = byId.get('ad2_ready_assignments_and_claimed_execution')!
    const readyItems = (readyCase.response?.items as Array<{ taskVersion: string }>) ?? []
    expect(readyItems).toHaveLength(1)
    expect(isDecimalInt64String(readyItems[0].taskVersion)).toBe(true)

    const pullCase = byId.get('ad3_bind_execution_pull_and_zero_submission_sync')!
    const pull = pullCase.response?.pull as { repositoryId: string; number: string }
    expect(isDecimalInt64String(pull.repositoryId)).toBe(true)
    expect(isDecimalInt64String(pull.number)).toBe(true)
    expect(pull.repositoryId).toBe('9007199254740993')

    const evidenceCase = byId.get('ad4_delivery_evidence_submit_and_latched_review_diff')! as FixtureCase & {
      incompleteEvidence: { current: { blockedReasons: string[]; checks: Array<{ runId: string }> } }
      submitResponse: { state: string; receipt: { taskVersion: string } }
      latchedDiff: { invalidated: boolean; invalidationReasons: string[] }
    }
    expect(evidenceCase.incompleteEvidence.current.blockedReasons).toContain('check_skipped:ci/test')
    expect(isDecimalInt64String(evidenceCase.incompleteEvidence.current.checks[0].runId)).toBe(true)
    expect(evidenceCase.submitResponse.state).toBe('WaitingReview')
    expect(evidenceCase.latchedDiff.invalidated).toBe(true)
  })

  it('canonicalizes payloads deterministically and rejects mismatched keys', () => {
    const a = canonicalizeDeliveryJson({ b: 2, a: { y: 1, x: '9007199254740993' } })
    const b = canonicalizeDeliveryJson({ a: { x: '9007199254740993', y: 1 }, b: 2 })
    const c = canonicalizeDeliveryJson({ a: { x: '9007199254740994', y: 1 }, b: 2 })
    expect(a).toBe(b)
    expect(a).not.toBe(c)
  })
})
