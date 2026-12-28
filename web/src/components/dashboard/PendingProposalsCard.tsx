import { useTranslation } from 'react-i18next'
import { LoadingSkeleton } from '../ui/LoadingSkeleton'
import { EmptyState } from '../ui/EmptyState'
import { LoadFailed } from '../ui/LoadFailed'
import { usePendingProposals } from '../../hooks/usePendingProposals'
import { proposalChipStyle, proposalTypeKey } from '../../utils/proposalDisplay'

interface PendingProposalsCardProps {
  onClick: () => void
}

export function PendingProposalsCard({ onClick }: PendingProposalsCardProps) {
  const { t } = useTranslation()
  const { data, isLoading, isError, refetch } = usePendingProposals()

  if (isLoading) {
    return (
      <div
        className="rounded-lg p-4"
        style={{
          background: 'var(--color-bg-card)',
          border: '1px solid var(--color-border)',
        }}
      >
        <div className="flex items-center justify-between mb-2">
          <LoadingSkeleton style={{ width: '50%', height: '14px' }} />
          <LoadingSkeleton style={{ width: '24px', height: '24px' }} />
        </div>
        <LoadingSkeleton style={{ width: '80%', height: '12px' }} />
        <div className="mt-2">
          <LoadingSkeleton style={{ width: '60%', height: '12px' }} />
        </div>
      </div>
    )
  }

  // [F1224-760]
  if (isError && data === undefined) {
    return (
      <div
        className="rounded-lg p-4"
        style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
      >
        <div className="text-label mb-2" style={{ color: 'var(--color-text-muted)' }}>
          {t('dashboard.widgets.pendingProposals')}
        </div>
        <LoadFailed onRetry={refetch} />
      </div>
    )
  }

  const proposals = data ?? []
  const count = proposals.length

  if (count === 0) {
    return (
      <div
        className="rounded-lg p-4"
        style={{
          background: 'var(--color-bg-card)',
          border: '1px solid var(--color-border)',
        }}
      >
        <div className="text-label mb-2" style={{ color: 'var(--color-text-muted)' }}>
          {t('dashboard.widgets.pendingProposals')}
        </div>
        <EmptyState messageKey="proposals.allCaughtUp" />
      </div>
    )
  }

  const countLabel = count >= 10 ? '10+' : String(count)
  const visibleChips = proposals.slice(0, 3)

  const handleKeyDown = (e: React.KeyboardEvent) => {
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      onClick()
    }
  }

  return (
    <article
      role="button"
      tabIndex={0}
      aria-label={t('dashboard.a11y.pendingProposals', { count })}
      className="rounded-lg p-4 transition-colors"
      style={{
        background: 'var(--color-bg-card)',
        border: '1px solid var(--color-border)',
        borderLeft: '4px solid var(--color-warning)',
        cursor: 'pointer',
      }}
      onClick={onClick}
      onKeyDown={handleKeyDown}
      onMouseEnter={(e) => {
        e.currentTarget.style.background = 'var(--color-bg-hover)'
      }}
      onMouseLeave={(e) => {
        e.currentTarget.style.background = 'var(--color-bg-card)'
      }}
    >
      <div className="flex items-center justify-between">
        <span className="text-label" style={{ color: 'var(--color-text-muted)' }}>
          {t('dashboard.widgets.pendingProposals')}
        </span>
        <span
          className="rounded-full font-mono text-caption px-2 py-0.5"
          aria-label={t('dashboard.a11y.pendingProposalsCount', { count })}
          style={{
            background: 'var(--color-status-on-hold-bg)', // [F0925-25]
            color: 'var(--color-warning)',
            border: '1px solid var(--color-warning)',
          }}
        >
          {countLabel}
        </span>
      </div>

      <div className="flex items-center gap-2 mt-3 flex-wrap">
        {visibleChips.map((proposal) => {
          // [F1224-333] An unknown type gets the neutral chip instead of throwing.
          const style = proposalChipStyle(proposal.type)
          return (
            <span
              key={proposal.id}
              aria-hidden="true"
              className="rounded text-caption px-1.5 py-0.5"
              style={{ background: style.bg, color: style.color }}
            >
              {t(proposalTypeKey(proposal.type, 'single'))}
            </span>
          )
        })}
      </div>
    </article>
  )
}
