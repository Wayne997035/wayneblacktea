import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import { uiLocale } from '../../utils/locale'
import type { RunAction, RunStep, RunSummary } from '../../types/api'
import { actionStateText, costText, failureText, stepText, worded } from './runText'

interface RunCardProps {
  run: RunSummary
}

const STATUS_STYLES: Record<string, React.CSSProperties> = {
  completed: { background: 'var(--color-status-active-bg)', color: 'var(--color-status-active-text)' },
  failed: { background: 'var(--color-error-bg)', color: 'var(--color-error)' },
}

const OTHER_STATUS_STYLE: React.CSSProperties = {
  background: 'var(--color-status-archived-bg)',
  color: 'var(--color-status-archived-text)',
}

// [F1224-571]
function startedText(startedAt: string): string {
  const date = new Date(startedAt)
  if (Number.isNaN(date.getTime())) return '—'
  return new Intl.DateTimeFormat(uiLocale(), { dateStyle: 'medium', timeStyle: 'short' }).format(date)
}

// [F1224-748] A tool step and its action share no id. Both are written once per
// call, in order: the nth of a name belongs to the nth, only when there are as
// many of one as of the other.
function actionOfStep({ steps, actions }: RunSummary, index: number): RunAction | undefined {
  const { type, capability } = steps[index]
  if (type !== 'capability') return undefined
  const same = (s: RunStep) => s.type === 'capability' && s.capability === capability
  const sameActions = actions.filter((a) => a.capability === capability)
  return steps.filter(same).length === sameActions.length ? sameActions[steps.slice(0, index).filter(same).length] : undefined
}

// [F1224-571] One run.
export function RunCard({ run }: RunCardProps) {
  const { t } = useTranslation()
  const headingId = useId()
  const toggleId = useId()
  const panelId = useId()
  const [open, setOpen] = useState(false)

  const summary = [
    run.models.join(', ') || t('runs.noModel'),
    t('runs.steps', { count: run.step_count }),
    costText(run.cost_micro_usd, run.cost_complete), // [F1224-572]
  ].join(' · ')

  return (
    <article
      aria-labelledby={headingId}
      className="rounded-md p-4 min-w-0 flex flex-col gap-2"
      style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
    >
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <h3 id={headingId} className="text-card-title min-w-0 break-words">
          <time dateTime={run.started_at}>{startedText(run.started_at)}</time>
          {` · ${worded('runs.trigger', run.trigger_type)}`}
        </h3>
        <span
          className="text-label rounded-full px-2 py-0.5 min-w-0 break-words"
          // [F1224-705] Own keys only: "constructor" or "__proto__" is not a style.
          style={Object.prototype.hasOwnProperty.call(STATUS_STYLES, run.status) ? STATUS_STYLES[run.status] : OTHER_STATUS_STYLE}
        >
          {worded('runs.status', run.status)}
        </span>
      </div>
      {/* [F1224-574] Only a failed run needs a reason. */}
      {run.status === 'failed' && (
        <p className="text-body-sm min-w-0 break-words" style={{ color: 'var(--color-error)' }}>
          {failureText(run.error_code, run.finish_reason)}
        </p>
      )}
      {/* [F1224-573] What the run did, or asked to do. */}
      {run.actions.length > 0 ? (
        <ul className="text-body-sm min-w-0">
          {run.actions.map((action, i) => (
            <li key={i} className="min-w-0 break-words">
              {t('runs.action', { name: worded('runs.capability', action.capability), state: actionStateText(action) })}
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-body-sm min-w-0 break-words">{t('runs.noActions')}</p>
      )}
      {/* [F1224-573] No approve button here: the chat page owns the decision. */}
      {run.actions.some((action) => action.approval === 'awaiting') && (
        <p
          className="rounded-md px-3 text-body-sm min-w-0 break-words flex flex-wrap items-center gap-x-2"
          style={{ background: 'var(--color-status-on-hold-bg)', color: 'var(--color-status-on-hold-text)' }}
        >
          <span className="min-w-0 break-words">{t('runs.awaiting')}</span>
          <Link to="/presence" className="inline-flex items-center min-h-11 underline min-w-0 break-words">
            {t('runs.goDecide')}
          </Link>
        </p>
      )}
      <p className="text-caption min-w-0 break-words" style={{ color: 'var(--color-text-muted)' }}>
        {summary}
      </p>
      {/* [F1224-577] The trace came with the run: opening it sends nothing. The
          name carries the heading so that every card's button differs. */}
      <button
        type="button"
        id={toggleId}
        aria-labelledby={`${toggleId} ${headingId}`}
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((v) => !v)}
        className="self-start rounded-md px-3 min-h-11 min-w-0 break-words text-body-sm"
        style={{ border: '1px solid var(--color-border)' }}
      >
        {t('runs.timeline.toggle')}
      </button>
      <div id={panelId} hidden={!open} className="min-w-0 text-body-sm">
        {run.steps.length > 0 ? (
          <ol>
            {run.steps.map((step, i) => (
              <li key={i} className="min-w-0 break-words">
                {stepText(step, actionOfStep(run, i))}
              </li>
            ))}
          </ol>
        ) : (
          <p className="min-w-0 break-words">{t('runs.timeline.empty')}</p>
        )}
      </div>
    </article>
  )
}
