import i18n from 'i18next'
import type { RunAction, RunStep } from '../../types/api'

// Pure wording helpers for RunCard. Every string that comes from the server is
// returned as plain text; a component renders it in a React text node only.

/** [F1224-575] The filters the server knows besides "everything". */
export const RUN_FILTERS = ['failed', 'awaiting', 'denied'] as const

/** [F1224-571] The wording for a server code, or the code itself when there is none. */
export function worded(prefix: string, code: string): string {
  const key = `${prefix}.${code}`
  return i18n.exists(key) ? i18n.t(key) : code
}

/** [F1224-573] A sentence with its code after it, when there is a code. */
export function withCode(text: string, code: string | undefined): string {
  return code ? i18n.t('runs.withCode', { text, code }) : text
}

// [F1224-574] The error code says more than the finish reason; a code with no
// wording is shown as it is.
export function failureText(errorCode: string | undefined, finishReason: string | undefined): string {
  const code = errorCode || finishReason
  if (!code) return i18n.t('runs.noReason')
  const key = `runs.reason.${code}`
  return i18n.exists(key) ? withCode(i18n.t(key), code) : code
}

// [F1224-573] The first rule that fits wins: what the user was asked to approve
// says more than the action's own status.
export function actionStateText(action: Pick<RunAction, 'status' | 'error_code' | 'approval'>): string {
  const { approval, status, error_code: code } = action
  if (approval === 'awaiting') return i18n.t('runs.state.awaiting')
  if (approval === 'expired') return i18n.t('runs.state.expired')
  if (status === 'executed') return i18n.t('runs.state.executed')
  if (status === 'denied' && code === 'user_rejected') return i18n.t('runs.state.rejected')
  if (status === 'denied') return withCode(i18n.t('runs.state.denied'), code)
  if (status === 'failed') return withCode(i18n.t('runs.state.failed'), code)
  return i18n.t('runs.state.unknown')
}

// [F1224-577]
function durationText(ms: number): string {
  if (ms < 100) return i18n.t('runs.durationShort')
  return i18n.t('runs.duration', { seconds: (ms / 1000).toFixed(1) })
}

// [F1224-577] A trace keeps what happened at the time: a proposed write stays
// pending there even after it was approved. [F1224-748] With the step's action, a
// decision made since is added to it.
function outcomeText({ type, status, error_code: code, finish_reason: reason }: RunStep, action?: RunAction): string {
  if (type === 'model_call' || type === 'context_compile') {
    return status === 'ok' ? '' : withCode(i18n.t('runs.state.failed'), code || reason)
  }
  if (type !== 'capability') return ''
  if (status === 'pending') {
    return action?.approval && action.approval !== 'awaiting'
      ? i18n.t('runs.state.proposedThen', { state: actionStateText(action) })
      : i18n.t('runs.state.proposed')
  }
  return actionStateText({ status: status ?? '', error_code: code })
}

/** [F1224-577] One line of the trace: name, subject, outcome, duration. */
export function stepText(step: RunStep, action?: RunAction): string {
  const key = `runs.timeline.${step.type}`
  const name = i18n.exists(key) ? i18n.t(key, { turn: step.turn }) : step.type
  const subject = step.model || (step.capability && worded('runs.capability', step.capability))
  const duration = step.duration_ms > 0 ? durationText(step.duration_ms) : ''
  return [name, subject, outcomeText(step, action), duration].filter(Boolean).join(' · ')
}

// [F1224-572] Costs are in millionths of a US dollar.
function amountText(microUsd: number): string {
  if (microUsd === 0) return '$0'
  if (microUsd < 100) return '< $0.0001'
  const usd = microUsd / 1_000_000
  return `$${usd.toFixed(microUsd < 1_000_000 ? 4 : 2)}`
}

/** [F1224-572] An incomplete sum is never worded as free or as the exact figure. */
export function costText(microUsd: number, complete: boolean): string {
  if (complete) return amountText(microUsd)
  if (microUsd < 100) return i18n.t('runs.cost.unknown')
  return i18n.t('runs.cost.atLeast', { cost: amountText(microUsd) })
}
