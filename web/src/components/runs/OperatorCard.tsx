import { useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'
import {
  buttonsFor,
  controlErrorText,
  nextText,
  operatorAbout,
  operatorName,
  reasonText,
  scheduleText,
  showsProposals,
  spentText,
  statusText,
  timeText,
  type OperatorAction,
} from './operatorText'
import { worded } from './runText'
import type { OperatorDryRun, OperatorLastRun, OperatorManifest, OperatorView } from '../../types/api'

const PAIR = (name: string): React.CSSProperties => ({
  background: `var(--color-status-${name}-bg)`,
  color: `var(--color-status-${name}-text)`,
})

// A Map, so a status such as "constructor" is just unknown. [F1224-705]
const STATUS_STYLES = new Map([
  ['active', PAIR('active')],
  ['running', PAIR('active')],
  ['degraded', { background: 'var(--color-error-bg)', color: 'var(--color-error)' }],
  ['paused', PAIR('on-hold')],
  ['not_configured', PAIR('on-hold')],
])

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

// [F1224-615] What the operator may do and how far one run may go.
function Settings({ manifest, version }: { manifest: OperatorManifest; version: number }) {
  const { t } = useTranslation()
  const { max_calls: calls, max_cost_micro_usd, max_duration_seconds, max_input_chars: chars } = manifest.budget
  const limits = t('operators.setting.limitsText', {
    calls,
    cost: spentText(max_cost_micro_usd),
    minutes: max_duration_seconds / 60,
    chars,
  })
  const rows = [
    ['can', manifest.capabilities.map((code) => worded('runs.capability', code)).join(', ')],
    ['limits', limits],
    ['version', String(version)],
  ]
  return (
    <dl className="min-w-0">
      {rows.map(([term, value]) => (
        <div key={term} className="min-w-0">
          <dt className="text-label min-w-0 break-words">{t(`operators.setting.${term}`)}</dt>
          <dd className="min-w-0 break-words">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

// [F1224-615] A preview of the latest dry run. The model wrote these strings:
// they are React text nodes only, never links or markup.
function DryRun({ dryRun }: { dryRun: OperatorDryRun }) {
  const { t } = useTranslation()
  const headingId = useId()
  const reason = reasonText(dryRun)
  return (
    <section
      aria-labelledby={headingId}
      className="rounded-md p-3 min-w-0 flex flex-col gap-2 text-body-sm"
      style={{ border: '1px dashed var(--color-border)' }}
    >
      <h4 id={headingId} className="text-label min-w-0 break-words">
        {t('operators.dry.title', { time: timeText(dryRun.finished_at), cost: spentText(dryRun.cost_micro_usd) })}
      </h4>
      <p className="min-w-0 break-words" style={{ color: 'var(--color-text-muted)' }}>
        {t('operators.dry.note')}
      </p>
      {dryRun.items.length > 0 ? (
        <ul className="flex flex-col gap-2 min-w-0">
          {dryRun.items.map((item, i) => (
            <li key={i} className="min-w-0">
              <p className="text-caption min-w-0 break-words">{worded('proposals.typeSingle', item.type)}</p>
              <p className="text-label min-w-0 break-words">{item.title}</p>
              <p className="min-w-0 whitespace-pre-wrap break-words">{item.content}</p>
            </li>
          ))}
        </ul>
      ) : (
        <>
          <p className="min-w-0 break-words">{worded('operators.dry', dryRun.outcome)}</p>
          {reason && <p className="min-w-0 break-words">{reason}</p>}
        </>
      )}
    </section>
  )
}

// [F1224-612] A browser drops the focus of a button that is disabled while its
// request runs. When the answer is in, give it back, unless the user moved on.
function useFocusBack(busy: boolean) {
  const heading = useRef<HTMLHeadingElement>(null)
  const pressed = useRef<HTMLButtonElement | null>(null)
  const wasBusy = useRef(false)
  const returned = useRef<HTMLButtonElement | null>(null)

  useEffect(() => {
    if (busy) {
      wasBusy.current = true
      returned.current = null
      return
    }
    if (!wasBusy.current) return
    wasBusy.current = false
    if (document.activeElement !== document.body) return
    const button = pressed.current
    returned.current = button && button.isConnected && !button.disabled ? button : null
    const target = returned.current ?? heading.current
    target?.focus({ preventScroll: true })
  }, [busy])

  // The read that follows the answer can take away the button that just got the focus.
  useEffect(() => {
    const button = returned.current
    if (!button || (button.isConnected && !button.disabled)) return
    returned.current = null
    if (document.activeElement === button || document.activeElement === document.body) {
      heading.current?.focus({ preventScroll: true })
    }
  })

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
  const panelId = useId()
  const [open, setOpen] = useState(false)
  const { heading, pressed } = useFocusBack(busy)
  const next = nextText(operator)
  const reason = operator.last_run ? reasonText(operator.last_run) : null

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
          style={STATUS_STYLES.get(operator.status) ?? PAIR('archived')}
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
        {/* [F1224-615] Sends nothing, so it stays usable while a control is out. */}
        <button
          type="button"
          id={`${buttonId}-settings`}
          aria-labelledby={`${buttonId}-settings ${headingId}`}
          aria-expanded={open}
          aria-controls={panelId}
          onClick={() => setOpen((v) => !v)}
          className="rounded-md px-3 min-h-11 min-w-0 break-words text-body-sm"
          style={{ border: '1px solid var(--color-border)' }}
        >
          {t('operators.settings')}
        </button>
      </div>
      <div id={panelId} hidden={!open} className="min-w-0 text-body-sm">
        <Settings manifest={operator.manifest} version={operator.version} />
      </div>
      {error !== undefined && (
        <p className="text-body-sm min-w-0 break-words" style={{ color: 'var(--color-error)' }} role="alert">
          {controlErrorText(error)}
        </p>
      )}
      {operator.dry_run && <DryRun dryRun={operator.dry_run} />}
    </article>
  )
}
