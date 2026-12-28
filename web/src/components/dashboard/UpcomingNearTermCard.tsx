import { useId } from 'react'
import { Clock } from 'lucide-react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { LoadingSkeleton } from '../ui/LoadingSkeleton'
import { EmptyState } from '../ui/EmptyState'
import { LoadFailed } from '../ui/LoadFailed'
import { useDashboardUpcoming, type UpcomingTask } from '../../hooks/useDashboardUpcoming'
import { formatDueDate } from '../../utils/dateFormat'

const MAX_TASKS = 5

interface TaskRowProps {
  task: UpcomingTask
}

function TaskRow({ task }: TaskRowProps) {
  return (
    <Link
      to={`/gtd?task_id=${task.id}`}
      className="flex min-h-11 sm:min-h-0 items-center justify-between gap-2 py-1.5 px-2 rounded"
      style={{
        color: 'var(--color-text-primary)',
        textDecoration: 'none',
      }}
      onMouseEnter={(e) => {
        e.currentTarget.style.background = 'var(--color-bg-hover)'
      }}
      onMouseLeave={(e) => {
        e.currentTarget.style.background = 'transparent'
      }}
    >
      <span className="text-body-sm flex-1 min-w-0 truncate">{task.title}</span>
      <span
        className="text-caption shrink-0"
        style={{ color: 'var(--color-text-muted)' }}
      >
        {formatDueDate(task.due_date)}
      </span>
    </Link>
  )
}

export function UpcomingNearTermCard() {
  const headerId = useId()
  const { t } = useTranslation()
  const { data, isLoading, isError, refetch } = useDashboardUpcoming()

  if (isLoading) {
    return (
      <div
        className="rounded-lg p-4"
        style={{
          background: 'var(--color-bg-card)',
          border: '1px solid var(--color-border)',
          minHeight: '120px',
        }}
      >
        <div className="flex items-center gap-2 mb-3">
          <LoadingSkeleton style={{ width: '16px', height: '16px' }} />
          <LoadingSkeleton style={{ width: '120px', height: '14px' }} />
        </div>
        <div className="flex flex-col gap-2">
          {Array.from({ length: 3 }, (_, i) => (
            <LoadingSkeleton key={i} style={{ width: '100%', height: '14px' }} />
          ))}
        </div>
      </div>
    )
  }

  const tasks = (data ?? []).slice(0, MAX_TASKS)

  return (
    <section
      aria-labelledby={headerId}
      className="rounded-lg p-4"
      style={{
        background: 'var(--color-bg-card)',
        border: '1px solid var(--color-border)',
      }}
    >
      <div className="flex items-center gap-2 mb-3">
        <Clock size={16} aria-hidden="true" style={{ color: 'var(--color-accent-blue)' }} />
        <span
          id={headerId}
          className="text-label"
          style={{ color: 'var(--color-text-muted)' }}
        >
          {t('dashboard.widgets.nearTermTasks', 'DUE THIS WEEK')}
        </span>
      </div>

      {isError && data === undefined ? (
        <LoadFailed onRetry={refetch} /> // [F1224-760]
      ) : tasks.length === 0 ? (
        <EmptyState messageKey="dashboard.noNearTermTasks" />
      ) : (
        <div role="list">
          {tasks.map((task) => (
            <div key={task.id} role="listitem">
              <TaskRow task={task} />
            </div>
          ))}
        </div>
      )}
    </section>
  )
}
