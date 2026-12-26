import { useEffect, useId, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import {
  buttonsFor,
  controlErrorText,
  lastReasonText,
  nextText,
  operatorAbout,
  operatorName,
  scheduleText,
  showsProposals,
  spentText,
  statusText,
  timeText,
  type OperatorAction,
} from './operatorText'
import { worded } from './runText'
import type { OperatorLastRun, OperatorView } from '../../types/api'

const PAIR = (name: string): React.CSSProperties => ({
  background: `var(--color-status-${name}-bg)`,
  color: `var(--color-status-${name}-text)`,
})

const STATUS_STYLES: Record<string, React.CSSProperties> = {
  active: PAIR('active'),
  running: PAIR('active'),
  degraded: { background: 'var(--color-error-bg)', color: 'var(--color-error)' },
  paused: PAIR('on-hold'),
  not_configured: PAIR('on-hold'),
}

// Stands for the link while the sentence around it is translated.
const SLOT = '\u0000'

// [F1224-611] "Last: time · outcome · proposals · cost", with the count as a link.
function LastRun({ last }: { last: OperatorLastRun }) {
  const { t } = useTranslation()
  const [before, after] = t('operators.last', { detail: SLOT }).split(SLOT)
  const count = last.proposals
  return (
    <>
      {before}
      {`${timeText(last.finished_at)} · ${worded('operators.outcome', last.outcome)} · `}
      {showsProposals(last) && (
        <>
          {count > 0 ? (
            <Link to="/proposals" className="underline">
              {t('operators.proposals', { count })}
            </Link>
          ) : (
            t('operators.noProposals')
          )}
          {' · '}
        </>
      )}
      {spentText(last.cost_micro_usd)}
      {after}
    </>
  )
}

// [F1224-612] A browser drops the focus of a button that is disabled while its
// request runs. When the answer is in, give it back, unless the user moved on.
function useFocusBack(busy: boolean) {
  const heading = useRef<HTMLHeadingElement>(null)
  const pressed = useRef<HTMLButtonElement | null>(null)
  const wasBusy = useRef(false)

  useEffect(() => {
    if (busy) {
      wasBusy.current = true
      return
    }
    if (!wasBusy.current) return
    wasBusy.current = false
    if (document.activeElement !== document.body) return
    const button = pressed.current
    const target = button && button.isConnected && !button.disabled ? button : heading.current
    target?.focus({ preventScroll: true })
  }, [busy])

  return { heading, pressed }
}

interface OperatorCardProps {
  operator: OperatorView
  /** A control of this card is on its way. */
  busy: boolean
  /** The code of the control that just failed; '' when the server gave none. */
  error?: string
  onSend: (action: OperatorAction) => void
}

// [F1224-611] One operator.
export function OperatorCard({ operator, busy, error, onSend }: OperatorCardProps) {
  const { t } = useTranslation()
  const headingId = useId()
  const buttonId = useId()
  const noteId = useId()
  const { heading, pressed } = useFocusBack(busy)
  const next = nextText(operator)
  const reason = operator.last_run ? lastReasonText(operator.last_run) : null

  return (
    <article
      aria-labelledby={headingId}
      className="rounded-md p-4 min-w-0 flex flex-col gap-2"
      style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
    >
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <h3 ref={heading} tabIndex={-1} id={headingId} className="text-card-title min-w-0 break-words">
          {operatorName(operator.key)}
        </h3>
        <span
          className="text-label rounded-full px-2 py-0.5 min-w-0 break-words"
          style={STATUS_STYLES[operator.status] ?? PAIR('archived')}
        >
          {statusText(operator)}
        </span>
      </div>
      <p className="text-body-sm min-w-0 break-words">{operatorAbout(operator)}</p>
      <ul className="text-body-sm min-w-0">
        <li className="min-w-0 break-words">{scheduleText(operator.manifest.schedule)}</li>
        {next && <li className="min-w-0 break-words">{next}</li>}
        <li className="min-w-0 break-words">
          {operator.last_run ? <LastRun last={operator.last_run} /> : t('operators.never')}
        </li>
        {reason && (
          <li className="min-w-0 break-words" style={{ color: 'var(--color-error)' }}>
            {reason}
          </li>
        )}
        {operator.failure_streak > 0 && (
          <li className="min-w-0 break-words">{t('operators.streak', { count: operator.failure_streak })}</li>
        )}
        <li className="min-w-0 break-words">
          {t('operators.spentToday', { cost: spentText(operator.today_spent_micro_usd) })}
        </li>
      </ul>
      {/* [F1224-612] Each name carries the heading, so no two cards share one. */}
      <div className="flex flex-wrap items-center gap-2 min-w-0">
        {buttonsFor(operator).map(({ action, label, disabled }) => (
          <span key={action} className="flex flex-wrap items-center gap-2 min-w-0">
            <button
              type="button"
              id={`${buttonId}-${action}`}
              aria-labelledby={`${buttonId}-${action} ${headingId}`}
              aria-describedby={action === 'dry-run' ? noteId : undefined}
              disabled={disabled || busy}
              onClick={(event) => {
                // [F1224-613] Disabling stops a run in progress: ask first.
                const name = operatorName(operator.key)
                if (action === 'disable' && !window.confirm(t('operators.confirmDisable', { name }))) return
                pressed.current = event.currentTarget
                onSend(action)
              }}
              className="rounded-md px-3 min-h-11 min-w-0 break-words text-body-sm disabled:opacity-50"
              style={{ border: '1px solid var(--color-border)' }}
            >
              {t(`operators.${label}`)}
            </button>
            {action === 'dry-run' && (
              <span id={noteId} className="text-caption min-w-0 break-words" style={{ color: 'var(--color-text-muted)' }}>
                {t('operators.dryRunNote')}
              </span>
            )}
          </span>
        ))}
      </div>
      {error !== undefined && (
        <p className="text-body-sm min-w-0 break-words" style={{ color: 'var(--color-error)' }} role="alert">
          {controlErrorText(error)}
        </p>
      )}
    </article>
  )
}
