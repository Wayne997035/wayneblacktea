import { useId } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { AiCostCard } from '../components/dashboard/AiCostCard'
import { OperatorPanel } from '../components/runs/OperatorPanel'
import { RunCard } from '../components/runs/RunCard'
import { RUN_FILTERS } from '../components/runs/runText'
import { EmptyState } from '../components/ui/EmptyState'
import { LoadingSkeleton } from '../components/ui/LoadingSkeleton'
import { useRuns } from '../hooks/useRuns'

interface FailureProps {
  messageKey: string
  onRetry: () => void
}

// [F1224-576] Local wording only: the server's error text is never shown.
function Failure({ messageKey, onRetry }: FailureProps) {
  const { t } = useTranslation()
  return (
    <div
      className="rounded-md p-3 min-w-0 flex flex-wrap items-center justify-between gap-2 text-body-sm"
      style={{ background: 'var(--color-error-bg)', border: '1px solid var(--color-error)', color: 'var(--color-error)' }}
      role="alert"
    >
      <span className="min-w-0 break-words">{t(messageKey)}</span>
      <button
        type="button"
        onClick={onRetry}
        className="rounded-md px-3 min-h-11"
        style={{ border: '1px solid var(--color-error)' }}
      >
        {t('common.retry')}
      </button>
    </div>
  )
}

// [F1224-572] [F1224-575] What each run did and cost, under the 30 day total.
export function RunsPage() {
  const { t } = useTranslation()
  const headingId = useId()
  const filterId = useId()
  const [searchParams, setSearchParams] = useSearchParams()

  // [F1224-575] The filter lives in the address; one it does not know is "all".
  const filter = RUN_FILTERS.find((f) => f === searchParams.get('filter')) ?? ''
  const {
    data,
    isPending,
    isError,
    isRefetchError,
    refetch,
    hasNextPage,
    isFetchingNextPage,
    isFetchNextPageError,
    fetchNextPage,
  } = useRuns(filter)
  const runs = data?.pages.flatMap((page) => page.runs) ?? []

  // `replace`: the back button leaves the page instead of undoing a filter.
  function choose(value: string) {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous)
        if (value) next.set('filter', value)
        else next.delete('filter')
        return next
      },
      { replace: true },
    )
  }

  return (
    <div className="p-4 sm:p-6 max-w-[960px] mx-auto flex flex-col gap-4 min-w-0">
      <h1 className="text-page-title min-w-0 break-words" style={{ color: 'var(--color-text-primary)' }}>
        {t('runs.title')}
      </h1>
      <p className="text-body-sm min-w-0 break-words" style={{ color: 'var(--color-text-muted)' }}>
        {t('runs.hint')}
      </p>
      {/* [F1224-572] The total covers more than the list, and says so. */}
      <AiCostCard />
      <p className="text-caption min-w-0 break-words" style={{ color: 'var(--color-text-muted)' }}>
        {t('runs.costScope')}
      </p>
      {/* [F1224-616] Reads and fails on its own; the history below does not wait. */}
      <OperatorPanel />
      <section aria-labelledby={headingId} className="flex flex-col gap-3 min-w-0">
        <h2 id={headingId} className="text-section min-w-0 break-words">
          {t('nav.runs')}
        </h2>
        <div className="flex flex-wrap items-center gap-2 min-w-0">
          <label htmlFor={filterId} className="text-label min-w-0 break-words">
            {t('runs.filter.label')}
          </label>
          <select
            id={filterId}
            value={filter}
            onChange={(e) => choose(e.target.value)}
            className="rounded-md px-3 text-body min-h-11 max-w-full"
            style={{
              background: 'var(--color-bg-input)',
              border: '1px solid var(--color-border)',
              color: 'var(--color-text-primary)',
            }}
          >
            <option value="">{t('runs.filter.all')}</option>
            {RUN_FILTERS.map((value) => (
              <option key={value} value={value}>
                {t(`runs.filter.${value}`)}
              </option>
            ))}
          </select>
        </div>
        {/* [F1224-576] What was read stays on screen through any later failure. */}
        {isRefetchError && <Failure messageKey="runs.refreshFailed" onRetry={() => void refetch()} />}
        {isPending ? (
          Array.from({ length: 3 }, (_, i) => <LoadingSkeleton key={i} className="h-24 w-full" />)
        ) : isError && !data ? (
          <Failure messageKey="runs.loadFailed" onRetry={() => void refetch()} />
        ) : runs.length === 0 ? (
          <EmptyState messageKey={filter ? 'runs.emptyFiltered' : 'runs.empty'} />
        ) : (
          <ul className="flex flex-col gap-3 min-w-0">
            {runs.map((run) => (
              <li key={run.id} className="min-w-0">
                <RunCard run={run} />
              </li>
            ))}
          </ul>
        )}
        {isFetchNextPageError ? (
          <Failure messageKey="runs.loadMoreFailed" onRetry={() => void fetchNextPage()} />
        ) : hasNextPage ? (
          <button
            type="button"
            onClick={() => void fetchNextPage()}
            disabled={isFetchingNextPage}
            aria-busy={isFetchingNextPage}
            className="self-center rounded-md px-4 min-h-11 text-body-sm disabled:opacity-50"
            style={{ background: 'var(--color-bg-input)', border: '1px solid var(--color-border)' }}
          >
            {t('runs.loadMore')}
          </button>
        ) : null}
      </section>
    </div>
  )
}
