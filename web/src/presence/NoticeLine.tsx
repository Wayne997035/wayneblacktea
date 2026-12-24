import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { useToday } from '../hooks/useToday'
import type { TodayNotice } from '../types/api'

// [F1224-485] The one reminder above the today summary. The task title is text
// someone else wrote: React text nodes only, and links go to fixed paths that
// never come from the data.

const LINKS: Record<string, string> = { due: '/gtd', tasks_stale: '/gtd', proposals_waiting: '/proposals' }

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
    return i18n.exists(key) ? t(key) : (notice.title ?? '')
  }
  if (kind === 'job_failed') {
    const key = `notice.job.${notice.ref}`
    return t('notice.jobFailed', { job: i18n.exists(key) ? t(key) : notice.ref })
  }
  return t(kind === 'tasks_stale' ? 'notice.tasksStale' : 'notice.proposalsWaiting', { count })
}

function Line({ notice }: { notice: TodayNotice }) {
  const { t } = useTranslation()
  const sentence = useSentence(notice)
  const to = LINKS[notice.kind]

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
    </section>
  )
}

export function NoticeLine() {
  const { data } = useToday()
  if (!data?.notice) return null
  return <Line key={data.notice.key} notice={data.notice} />
}
