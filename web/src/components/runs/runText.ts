import i18n from 'i18next'
import type { RunAction } from '../../types/api'

// Pure wording helpers for RunCard. Every string that comes from the server is
// returned as plain text; a component renders it in a React text node only.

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
