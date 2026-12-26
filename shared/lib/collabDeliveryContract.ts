import {
  COLLAB_ALLOWED_AGENT_ACTIONS,
  COLLAB_DELIVERY_CHECK_MODES,
  COLLAB_DELIVERY_MODES,
  COLLAB_DELIVERY_SCHEMA_VERSION,
  COLLAB_DELIVERY_TIMINGS,
  COLLAB_EXECUTION_STATES,
  type CollabAdaptedDeliveryResult,
  type CollabDeliveryPolicyEnvelope,
} from '../types/collab-delivery'

const DECIMAL_UINT64 = /^(?:0|[1-9][0-9]{0,19})$/
const MAX_INT64 = 9223372036854775807n

export function isDecimalInt64String(value: unknown): value is string {
  if (typeof value !== 'string' || !DECIMAL_UINT64.test(value)) return false
  try {
    return BigInt(value) <= MAX_INT64
  } catch {
    return false
  }
}

export function canonicalizeDeliveryJson(value: unknown): string {
  if (value === null || typeof value !== 'object') return JSON.stringify(value)
  if (Array.isArray(value)) return `[${value.map(canonicalizeDeliveryJson).join(',')}]`
  const entries = Object.entries(value as Record<string, unknown>)
    .filter(([, v]) => v !== undefined)
    .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
  return `{${entries.map(([k, v]) => `${JSON.stringify(k)}:${canonicalizeDeliveryJson(v)}`).join(',')}}`
}

export function adaptDeliveryPolicyEnvelope(raw: unknown): CollabAdaptedDeliveryResult {
  if (!raw || typeof raw !== 'object') {
    return { automationDisabled: true, fallbackManual: true, reason: 'invalid_envelope' }
  }
  const env = raw as CollabDeliveryPolicyEnvelope
  if (env.schemaVersion !== COLLAB_DELIVERY_SCHEMA_VERSION) {
    return { automationDisabled: true, fallbackManual: true, reason: 'unsupported_schema_version' }
  }
  if (env.state !== undefined && !COLLAB_EXECUTION_STATES.includes(env.state as (typeof COLLAB_EXECUTION_STATES)[number])) {
    return { automationDisabled: true, fallbackManual: true, reason: 'unknown_execution_state' }
  }
  if (env.policy) {
    if (env.policy.mode !== undefined && !COLLAB_DELIVERY_MODES.includes(env.policy.mode as (typeof COLLAB_DELIVERY_MODES)[number])) {
      return { automationDisabled: true, fallbackManual: true, reason: 'unknown_delivery_mode' }
    }
    if (env.policy.timing !== undefined && !COLLAB_DELIVERY_TIMINGS.includes(env.policy.timing as (typeof COLLAB_DELIVERY_TIMINGS)[number])) {
      return { automationDisabled: true, fallbackManual: true, reason: 'unknown_delivery_timing' }
    }
    if (env.policy.checkMode !== undefined && !COLLAB_DELIVERY_CHECK_MODES.includes(env.policy.checkMode as (typeof COLLAB_DELIVERY_CHECK_MODES)[number])) {
      return { automationDisabled: true, fallbackManual: true, reason: 'unknown_check_mode' }
    }
    if (env.policy.allowedActions?.some(a => !COLLAB_ALLOWED_AGENT_ACTIONS.includes(a as (typeof COLLAB_ALLOWED_AGENT_ACTIONS)[number]))) {
      return { automationDisabled: true, fallbackManual: true, reason: 'unknown_agent_action' }
    }
  }
  return { automationDisabled: false, fallbackManual: false, reason: null }
}
