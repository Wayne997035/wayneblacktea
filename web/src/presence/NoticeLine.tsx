import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { NOTICE_KINDS, useMuteActions } from '../hooks/useAttention'
import { useToday } from '../hooks/useToday'
import type { TodayNotice } from '../types/api'

// [F1224-485] The one reminder above the today summary. The task title is text
// someone else wrote: React text nodes only, and links go to fixed paths that
// never come from the data.

const LINKS: Record<string, string> = { due: '/gtd', tasks_stale: '/gtd', proposals_waiting: '/proposals' }

const DUE_WHENS: readonly string[] = ['overdue', 'today', 'tomorrow']

const isText = (value: unknown): value is string => typeof value === 'string' && value !== ''

// [F1224-487] A notice this page cannot word in full is not shown at all.
function isReadable(notice: TodayNotice, hasText: (key: string) => boolean): boolean {
  const { key, kind, when, title, ref, count } = notice
  if (!isText(key) || !(NOTICE_KINDS as readonly string[]).includes(kind)) return false
  if (kind === 'due') return DUE_WHENS.includes(when ?? '') && isText(title)
  if (kind === 'setup') return (isText(ref) && hasText(`today.setup.${ref}`)) || isText(title)
  if (kind === 'job_failed') return isText(ref)
  return Number.isInteger(count) && count > 0
}

// [F1224-485]
function useSentence(notice: TodayNotice): string {
  const { t, i18n } = useTranslation()
  const { kind, count } = notice
  if (kind === 'due') {
    const others = Number.isInteger(count) && count > 0 ? t('notice.others', { count }) : ''
    return t(`notice.due.${notice.when}`, { title: notice.title }) + others
  }
  if (kind === 'setup') {
    const key = `today.setup.${notice.ref}`
    return isText(notice.ref) && i18n.exists(key) ? t(key) : (notice.title ?? '')
  }
  if (kind === 'job_failed') {
    const key = `notice.job.${notice.ref}`
    return t('notice.jobFailed', { job: i18n.exists(key) ? t(key) : notice.ref })
  }
  return t(kind === 'tasks_stale' ? 'notice.tasksStale' : 'notice.proposalsWaiting', { count })
}

const buttonClass = 'rounded-md px-3 min-h-11 text-body-sm disabled:opacity-50'
const buttonStyle = { border: '1px solid var(--color-border)' }

// [F1224-486] No confirmation (the workspace page can turn things back on) and
// no optimistic update: the line changes when the data read again says so.
function Line({ notice }: { notice: TodayNotice }) {
  const { t } = useTranslation()
  const sentence = useSentence(notice)
  const to = LINKS[notice.kind]
  const { busy, failed, put } = useMuteActions()
  const actions = [
    { labelKey: 'notice.ack', onClick: () => put(notice.key, 'ack') },
    { labelKey: 'notice.later', onClick: () => put(notice.key, 'tomorrow') },
    { labelKey: 'notice.muteKind', onClick: () => put(`kind:${notice.kind}`, 'forever') },
  ]

  return (
    <section
      aria-label={t('notice.region')}
      className="rounded-md px-4 py-3 min-w-0 flex flex-wrap items-center gap-x-4 gap-y-2 text-body-sm"
      style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-accent-blue)' }}
    >
      <p className="flex-1 basis-60 min-w-0 break-words">
        {to ? (
          <Link to={to} className="hover:underline">
            {sentence}
          </Link>
        ) : (
          sentence
        )}
      </p>
      {actions.map((action) => (
        <button
          key={action.labelKey}
          type="button"
          className={buttonClass}
          style={buttonStyle}
          disabled={busy}
          onClick={action.onClick}
        >
          {t(action.labelKey)}
        </button>
      ))}
      {failed && (
        <p role="alert" className="basis-full" style={{ color: 'var(--color-error)' }}>
          {t('notice.failed')}
        </p>
      )}
    </section>
  )
}

// [F1224-487] No frame, no "nothing to say", nothing while loading. Keyed by the
// notice so that the next one starts without the last one's failure line.
export function NoticeLine() {
  const { i18n } = useTranslation()
  const { data, isError } = useToday()
  const notice = isError ? undefined : data?.notice
  if (!notice || !isReadable(notice, (key) => i18n.exists(key))) return null
  return <Line key={notice.key} notice={notice} />
}
