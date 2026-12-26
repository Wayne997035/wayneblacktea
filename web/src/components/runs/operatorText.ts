import i18n from 'i18next'
import { uiLocale } from '../../utils/locale'
import { costText, withCode, worded } from './runText'
import type { OperatorLastRun, OperatorView } from '../../types/api'

export type OperatorAction = 'pause' | 'resume' | 'disable' | 'run' | 'dry-run'

export interface OperatorButton {
  action: OperatorAction
  /** Under `operators.`. */
  label: 'pause' | 'resume' | 'enable' | 'run' | 'dryRun' | 'disable'
  disabled: boolean
}

const LIFECYCLES = ['active', 'paused', 'degraded', 'disabled']

/**
 * [F1224-612] Which controls a card offers. `lifecycle` decides which buttons
 * there are, because `status` says "running" over it; `status` and `lifecycle`
 * decide whether a run can be asked for.
 */
export function buttonsFor({ status, lifecycle }: OperatorView): OperatorButton[] {
  const button = (action: OperatorAction, label: OperatorButton['label'], disabled = false) => ({
    action,
    label,
    disabled,
  })
  if (!LIFECYCLES.includes(lifecycle)) return [button('disable', 'disable')]
  const noRun = status === 'running' || status === 'not_configured' || lifecycle === 'disabled'
  return [
    ...(lifecycle === 'active' || lifecycle === 'degraded' ? [button('pause', 'pause')] : []),
    ...(lifecycle === 'paused' || lifecycle === 'degraded' ? [button('resume', 'resume')] : []),
    ...(lifecycle === 'disabled' ? [button('resume', 'enable')] : []),
    button('run', 'run', noRun),
    button('dry-run', 'dryRun', noRun),
    ...(lifecycle !== 'disabled' ? [button('disable', 'disable')] : []),
  ]
}

// Pure wording helpers for the operator cards. Every string from the server is
// returned as plain text; a component renders it in a React text node only.

/** [F1224-611] A time in the interface language, or a dash when it cannot be read. */
export function timeText(iso: string): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return '—'
  return new Intl.DateTimeFormat(uiLocale(), { dateStyle: 'medium', timeStyle: 'short' }).format(date)
}

/** [F1224-611] The weekly slot, in the schedule's own time (Taipei). */
export function scheduleText({ weekday, hour, minute }: OperatorView['manifest']['schedule']): string {
  const time = `${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')}`
  return i18n.t('operators.schedule', { day: i18n.t(`operators.day.${weekday}`), time })
}

/**
 * [F1224-611] What comes next, or nothing. "Trying again" is only true when the
 * next run is the retry itself: the two times are then one and the same. An old
 * `backoff_until` can outlive the retry it was for.
 */
export function nextText({ next_run_at: next, backoff_until: backoff, last_run: last }: OperatorView): string | null {
  if (!next) return null
  if (last?.outcome === 'failed' && backoff === next) return i18n.t('operators.backoff', { time: timeText(backoff) })
  return i18n.t('operators.next', { time: timeText(next) })
}

/** [F1224-611] A proposal count is only said when there is something to say. */
export function showsProposals({ outcome, proposals }: OperatorLastRun): boolean {
  return outcome === 'succeeded' || proposals > 0
}

/** [F1224-611] The cost of one run or of one day; these are always complete sums. */
export const spentText = (microUsd: number): string => costText(microUsd, true)

// [F1224-617] The run history words the same capabilities and codes from
// `runs.capability.*` and `runs.reason.*`: a new one needs wording in both places.

/** [F1224-611] Why a failed run or dry run failed; a code with no wording is shown alone. */
export function reasonText({ outcome, error_code: code }: { outcome: string; error_code?: string }): string | null {
  if (outcome !== 'failed' || !code) return null
  const key = `operators.reason.${code}`
  return i18n.exists(key) ? withCode(i18n.t(key), code) : code
}

/** [F1224-614] Local wording only: the server's own text is never shown. */
export function controlErrorText(code: string): string {
  const key = `operators.error.${code}`
  return code && i18n.exists(key) ? i18n.t(key) : i18n.t('operators.error.generic')
}

export const operatorName = (key: string): string =>
  i18n.exists(`operators.name.${key}`) ? i18n.t(`operators.name.${key}`) : key

export const operatorAbout = ({ key, manifest }: OperatorView): string =>
  i18n.exists(`operators.about.${key}`) ? i18n.t(`operators.about.${key}`) : manifest.objective

/** [F1224-611] A run that is being disabled is still running for a moment. */
export function statusText({ status, lifecycle }: OperatorView): string {
  if (status === 'running' && lifecycle === 'disabled') return i18n.t('operators.stopping')
  return worded('operators.status', status)
}
