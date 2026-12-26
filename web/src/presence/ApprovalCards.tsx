import { useEffect, useId, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import {
  isActionable,
  useApprovalClock,
  useApprovalDecisions,
  useApprovals,
  useRefetchApprovalsOnFocus,
} from '../hooks/useApprovals'
import { taipeiDay } from '../utils/dueDate'
import type { ApprovalView } from '../types/api'

// [F1224-320] What the user is asked to approve. The arguments were written by a
// model: React text nodes only (no links, no markdown), every value in full, and
// no approve button for anything this page does not recognize.

const KNOWN_FIELDS: ReadonlySet<string> = new Set(['title', 'description', 'due_date'])

const mutedStyle = { color: 'var(--color-text-muted)' }
const warningStyle = { color: 'var(--color-warning)' }

/** Midnight UTC of a real "YYYY-MM-DD" day, otherwise null. */
function parseDay(value: string): Date | null {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return null
  const date = new Date(`${value}T00:00:00Z`)
  return !Number.isNaN(date.getTime()) && date.toISOString().startsWith(value) ? date : null
}

interface Field {
  name: string
  text: string
  known: boolean
  day: Date | null
}

function readArgs(view: ApprovalView): { fields: Field[]; recognized: boolean } {
  const { args, capability } = view
  if (typeof args !== 'object' || args === null || Array.isArray(args)) {
    return { fields: [{ name: 'args', text: JSON.stringify(args) ?? '', known: false, day: null }], recognized: false }
  }
  let recognized = capability === 'create_task'
  let titled = false
  const fields = Object.entries(args).map(([name, raw]: [string, unknown]): Field => {
    const known = KNOWN_FIELDS.has(name)
    const day = name === 'due_date' && typeof raw === 'string' ? parseDay(raw) : null
    if (!known || typeof raw !== 'string' || (name === 'due_date' && !day)) recognized = false
    if (name === 'title') titled = true
    return { name, text: typeof raw === 'string' ? raw : JSON.stringify(raw), known, day }
  })
  return { fields, recognized: recognized && titled }
}

interface CardProps {
  view: ApprovalView
  now: number
  sending: boolean
  changed: boolean
  failed: boolean
  onApprove: () => void
  onReject: () => void
}

function Card({ view, now, sending, changed, failed, onApprove, onReject }: CardProps) {
  const { t, i18n } = useTranslation()
  const headingId = useId()
  const { fields, recognized } = readArgs(view)
  const awaiting = view.state === 'awaiting'
  const disabled = sending || !isActionable(view, now)
  const expires = new Date(view.expires_at)

  // [F1224-320] Formatted in UTC so the browser zone cannot move the day.
  const dayText = (day: Date) =>
    new Intl.DateTimeFormat(i18n.language, { dateStyle: 'full', timeZone: 'UTC' }).format(day)

  return (
    <article
      data-approval={view.id}
      aria-labelledby={headingId}
      className="rounded-md p-4 min-w-0 flex flex-col gap-2"
      style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-warning)' }}
    >
      <h2 id={headingId} className="text-body-sm font-semibold break-words">
        {view.capability === 'create_task' ? t('approvals.capability.create_task') : view.capability}
      </h2>

      <dl className="flex flex-col gap-2 text-sm min-w-0">
        {fields.map((field) => (
          <div key={field.name} className="min-w-0">
            <dt className="text-caption" style={mutedStyle}>
              {field.known ? t(`approvals.field.${field.name}`) : field.name}
            </dt>
            <dd data-field={field.name} className="whitespace-pre-wrap break-words">
              {field.day ? dayText(field.day) : field.text}
            </dd>
            {awaiting && field.day && field.text < taipeiDay(new Date(now)) && (
              <dd className="text-caption" style={warningStyle}>
                {t('approvals.datePassed')}
              </dd>
            )}
          </div>
        ))}
      </dl>

      {changed && (
        <p role="status" className="text-sm" style={warningStyle}>
          {t('approvals.targetChanged')}
        </p>
      )}

      {awaiting ? (
        <>
          {!recognized && (
            <p className="text-sm" style={warningStyle}>
              {t('approvals.unknown')}
            </p>
          )}
          {!Number.isNaN(expires.getTime()) && (
            <p className="text-caption" style={mutedStyle}>
              {t('approvals.expiresAt', {
                time: new Intl.DateTimeFormat(i18n.language, { dateStyle: 'medium', timeStyle: 'short' }).format(
                  expires,
                ),
              })}
            </p>
          )}
          {failed && (
            <p role="status" className="text-sm" style={{ color: 'var(--color-error)' }}>
              {t('approvals.tryAgain')}
            </p>
          )}
          <div className="flex gap-2 justify-end">
            <button
              type="button"
              onClick={onReject}
              disabled={disabled}
              className="rounded-md px-4 py-2 text-sm min-h-11 min-w-11 disabled:opacity-50"
              style={{ border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }}
            >
              {t('approvals.reject')}
            </button>
            {recognized && (
              <button
                type="button"
                onClick={onApprove}
                disabled={disabled}
                className="rounded-md px-4 py-2 text-sm min-h-11 min-w-11 disabled:opacity-50"
                style={{ background: 'var(--color-accent-blue)', color: 'var(--color-bg-base)' }}
              >
                {t('approvals.approve')}
              </button>
            )}
          </div>
        </>
      ) : (
        // [F1224-322] A decided or expired card keeps one result line and no buttons.
        <p role="status" className="text-sm" style={mutedStyle}>
          {view.state === 'executed' && (
            <>
              {t('approvals.executed')}{' '}
              <Link to="/gtd" className="underline" style={{ color: 'var(--color-accent-blue)' }}>
                {t('approvals.openTasks')}
              </Link>
            </>
          )}
          {view.state === 'rejected' && t('approvals.rejected')}
          {view.state === 'expired' && t('approvals.expired')}
        </p>
      )}
    </article>
  )
}

const without = (set: ReadonlySet<string>, id: string) => new Set([...set].filter((v) => v !== id))

interface ApprovalCardsProps {
  /** [F1224-742] Called once for each card that can be decided and was not there at first. */
  onNewCard?: (card: HTMLElement) => void
}

export function ApprovalCards({ onNewCard }: ApprovalCardsProps) {
  const { t } = useTranslation()
  const { data, isError, refetch } = useApprovals()
  useRefetchApprovalsOnFocus()
  const { sending, approve, reject } = useApprovalDecisions()
  const now = useApprovalClock(data)
  // [F1224-322] Held here, not in the list data: a re-read must not clear them.
  const [changed, setChanged] = useState<ReadonlySet<string>>(new Set())
  const [failed, setFailed] = useState<ReadonlySet<string>>(new Set())

  const sectionRef = useRef<HTMLElement>(null)
  /** [F1224-742] ids seen since this mount; null until the first list, cached or read */
  const seenRef = useRef<Set<string> | null>(null)

  useEffect(() => {
    if (!data) return
    const seen = seenRef.current
    if (seen === null) {
      seenRef.current = new Set(data.map((view) => view.id))
      return
    }
    for (const view of data) {
      if (seen.has(view.id)) continue
      seen.add(view.id)
      if (!isActionable(view, Date.now())) continue
      const cards = sectionRef.current?.querySelectorAll<HTMLElement>('[data-approval]') ?? []
      const card = Array.from(cards).find((el) => el.dataset.approval === view.id)
      if (card) onNewCard?.(card)
    }
  }, [data, onNewCard])

  const decide = async (view: ApprovalView, send: typeof approve) => {
    setFailed((prev) => without(prev, view.id))
    const outcome = await send(view)
    if (outcome === null || outcome.ok) return
    if (outcome.code === 'target_changed') setChanged((prev) => new Set(prev).add(view.id))
    // Decided elsewhere or expired: the list just read again says which.
    else if (outcome.code !== 'already_decided' && outcome.status !== 410) {
      setFailed((prev) => new Set(prev).add(view.id))
    }
  }

  if (!isError && !data?.length) return null

  return (
    <section ref={sectionRef} aria-label={t('approvals.region')} className="flex flex-col gap-3 min-w-0">
      {/* [F1224-322] A failed read never hides the cards already on screen. */}
      {isError && (
        <div className="flex items-center gap-3 flex-wrap text-sm">
          <p role="status" style={{ color: 'var(--color-error)' }}>
            {t('approvals.loadFailed')}
          </p>
          <button
            type="button"
            onClick={() => void refetch()}
            className="rounded-md px-4 py-2 min-h-11 min-w-11"
            style={{ border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }}
          >
            {t('approvals.retry')}
          </button>
        </div>
      )}
      {data?.map((view) => (
        <Card
          key={view.id}
          view={view}
          now={now}
          sending={sending.has(view.id)}
          changed={changed.has(view.id)}
          failed={failed.has(view.id)}
          onApprove={() => void decide(view, approve)}
          onReject={() => void decide(view, reject)}
        />
      ))}
    </section>
  )
}
