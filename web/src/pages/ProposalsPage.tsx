import { useState, useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { uiLocale } from '../utils/locale'
import { CheckCircle, XCircle } from 'lucide-react'
import { useAllProposals } from '../hooks/usePendingProposals'
import { useResolveProposal } from '../hooks/useResolveProposal'
import { LoadingSkeleton } from '../components/ui/LoadingSkeleton'
import { EmptyState } from '../components/ui/EmptyState'
import type { PendingProposal } from '../types/api'

type Tab = 'pending' | 'accepted' | 'rejected' | 'all'

function ProposalTypeBadge({ type }: { type: PendingProposal['type'] }) {
  const colorMap: Record<PendingProposal['type'], { bg: string; text: string }> = {
    goal:      { bg: 'var(--color-status-active-bg)',    text: 'var(--color-status-active-text)' },
    project:   { bg: 'var(--color-status-on-hold-bg)',   text: 'var(--color-status-on-hold-text)' },
    task:      { bg: 'var(--color-status-archived-bg)',  text: 'var(--color-status-archived-text)' },
    // [F0925-25] --color-accent-blue-bg newly defined in @theme, fallback dropped.
    // --color-status-on-hold-bg was ALREADY defined (#2e1f00) before this change, so its
    // rgba(210,153,34,.15) fallback here was already dead/unreachable — dropping it changes nothing rendered.
    concept:   { bg: 'var(--color-accent-blue-bg)', text: 'var(--color-accent-blue)' },
    knowledge: { bg: 'var(--color-status-completed-bg)', text: 'var(--color-status-completed-text)' },
    decision:  { bg: 'var(--color-status-on-hold-bg)', text: 'var(--color-status-on-hold-text)' },
  }
  const { bg, text } = colorMap[type]
  return (
    <span
      className="px-2 py-0.5 rounded-full font-mono text-label whitespace-nowrap uppercase"
      style={{ background: bg, color: text, fontSize: '10px' }}
    >
      {type}
    </span>
  )
}

function ProposalStatusBadge({ status }: { status: PendingProposal['status'] }) {
  const { t } = useTranslation()
  const styleMap: Record<PendingProposal['status'], { bg: string; text: string }> = {
    pending:  { bg: 'var(--color-status-on-hold-bg)',   text: 'var(--color-status-on-hold-text)' },
    accepted: { bg: 'var(--color-status-completed-bg)', text: 'var(--color-status-completed-text)' },
    rejected: { bg: 'var(--color-status-archived-bg)',  text: 'var(--color-status-archived-text)' },
  }
  const { bg, text } = styleMap[status]
  return (
    <span
      className="px-2 py-0.5 rounded-full font-mono text-label whitespace-nowrap"
      style={{ background: bg, color: text, fontSize: '10px' }}
    >
      {t(`proposals.statusBadge.${status}`)}
    </span>
  )
}

function ProposalCard({ proposal }: { proposal: PendingProposal }) {
  const { t } = useTranslation()
  const { mutate: resolve, isPending, isError } = useResolveProposal()
  const [confirming, setConfirming] = useState(false)
  const dismissTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)

  useEffect(() => {
    if (confirming) {
      dismissTimerRef.current = setTimeout(() => {
        setConfirming(false)
      }, 8000)
    }
    return () => {
      if (dismissTimerRef.current !== null) {
        clearTimeout(dismissTimerRef.current)
        dismissTimerRef.current = null
      }
    }
  }, [confirming])

  const title = 'title' in proposal.payload ? proposal.payload.title : ''
  const content = 'content' in proposal.payload ? proposal.payload.content : ''

  function handleAccept() {
    resolve({ id: proposal.id, action: 'accept' })
  }

  function handleReject() {
    if (!confirming) {
      setConfirming(true)
      return
    }
    resolve({ id: proposal.id, action: 'reject' })
    setConfirming(false)
  }

  return (
    <article
      className="rounded-lg p-4"
      style={{
        background: 'var(--color-bg-card)',
        border: '1px solid var(--color-border)',
      }}
    >
      <div className="flex items-start justify-between gap-3 mb-2">
        <div className="flex items-center gap-2 flex-wrap">
          <ProposalTypeBadge type={proposal.type} />
          {proposal.status !== 'pending' && (
            <ProposalStatusBadge status={proposal.status} />
          )}
        </div>
        <span className="text-caption shrink-0" style={{ color: 'var(--color-text-muted)' }}>
          {new Date(proposal.created_at).toLocaleDateString(uiLocale(), {
            month: 'short',
            day: 'numeric',
          })}
        </span>
      </div>

      {title && (
        <p className="text-body font-medium mb-1" style={{ color: 'var(--color-text-primary)' }}>
          {title}
        </p>
      )}

      {content && (
        <p
          className="text-body-sm mb-3"
          style={{
            color: 'var(--color-text-muted)',
            display: '-webkit-box',
            WebkitLineClamp: 3,
            WebkitBoxOrient: 'vertical',
            overflow: 'hidden',
          }}
        >
          {content}
        </p>
      )}

      {isError && (
        <p
          className="text-body-sm mt-2"
          role="alert"
          style={{ color: 'var(--color-error)' }}
        >
          {t('common.errors.saveFailed')}
        </p>
      )}

      {proposal.status === 'pending' && (
        <div className="flex items-center gap-2 mt-3">
          <button
            type="button"
            disabled={isPending}
            onClick={handleAccept}
            className="flex items-center gap-1.5 px-3 py-1.5 rounded-md text-body-sm transition-colors"
            style={{
              background: 'var(--color-status-completed-bg)',
              color: 'var(--color-status-completed-text)',
              border: 'none',
              cursor: isPending ? 'not-allowed' : 'pointer',
              opacity: isPending ? 0.6 : 1,
            }}
          >
            <CheckCircle size={13} aria-hidden="true" />
            {t('knowledge.proposals.accept')}
          </button>

          <button
            type="button"
            disabled={isPending}
            onClick={handleReject}
            className="flex items-center gap-1.5 px-3 py-1.5 rounded-md text-body-sm transition-colors"
            style={{
              // [F0925-25] --color-error-bg already defined (#2e0a0a); fallback was already dead, drop it.
              background: confirming ? 'var(--color-error-bg)' : 'var(--color-bg-input)',
              color: confirming ? 'var(--color-error)' : 'var(--color-text-muted)',
              border: `1px solid ${confirming ? 'var(--color-error)' : 'var(--color-border)'}`,
              cursor: isPending ? 'not-allowed' : 'pointer',
              opacity: isPending ? 0.6 : 1,
            }}
          >
            <XCircle size={13} aria-hidden="true" />
            {confirming ? t('knowledge.proposals.confirmReject') : t('knowledge.proposals.reject')}
          </button>
        </div>
      )}
    </article>
  )
}

const TABS: Tab[] = ['pending', 'accepted', 'rejected', 'all']

export function ProposalsPage() {
  const { t } = useTranslation()
  const [tab, setTab] = useState<Tab>('pending')
  const { data: proposals, isLoading, isError } = useAllProposals(tab)
  const tabRefs = useRef<(HTMLButtonElement | null)[]>([])

  function handleTabKeyDown(e: React.KeyboardEvent, idx: number) {
    if (e.key === 'ArrowRight') {
      e.preventDefault()
      const next = (idx + 1) % TABS.length
      setTab(TABS[next])
      tabRefs.current[next]?.focus()
    } else if (e.key === 'ArrowLeft') {
      e.preventDefault()
      const prev = (idx - 1 + TABS.length) % TABS.length
      setTab(TABS[prev])
      tabRefs.current[prev]?.focus()
    }
  }

  return (
    <div className="p-6 max-w-[900px] mx-auto">
      <div className="flex items-center justify-between mb-4">
        <h1 className="text-page-title" style={{ color: 'var(--color-text-primary)' }}>
          {t('knowledge.proposals.sectionTitle')}
        </h1>
      </div>

      {/* Tabs */}
      <div
        role="tablist"
        aria-label={t('knowledge.proposals.sectionTitle')}
        className="flex gap-1 mb-6 p-1 rounded-lg"
        style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)', width: 'fit-content' }}
      >
        {TABS.map((t_, idx) => (
          <button
            key={t_}
            ref={(el) => { tabRefs.current[idx] = el }}
            id={`tab-${t_}`}
            type="button"
            role="tab"
            aria-selected={tab === t_}
            aria-controls="tabpanel"
            onClick={() => setTab(t_)}
            onKeyDown={(e) => handleTabKeyDown(e, idx)}
            className="px-4 py-1.5 rounded-md text-body-sm transition-colors"
            style={{
              background: tab === t_ ? 'var(--color-accent-blue)' : 'transparent',
              color: tab === t_ ? 'var(--color-bg-base)' : 'var(--color-text-muted)',
              border: 'none',
              cursor: 'pointer',
            }}
          >
            {t(`proposals.tabs.${t_}`)}
          </button>
        ))}
      </div>

      {isError && (
        <div
          className="rounded-md p-3 mb-6 text-body-sm"
          style={{
            background: 'var(--color-error-bg)', // [F0925-25]
            border: '1px solid var(--color-error)',
            color: 'var(--color-error)',
          }}
          role="alert"
        >
          {t('error.loadFailed')}
        </div>
      )}

      <div id="tabpanel" role="tabpanel" aria-labelledby={`tab-${tab}`}>
        {isLoading ? (
          <div className="space-y-3">
            {Array.from({ length: 4 }, (_, i) => (
              <LoadingSkeleton key={i} className="h-24 w-full" />
            ))}
          </div>
        ) : !proposals || proposals.length === 0 ? (
          <EmptyState messageKey="proposals.allCaughtUp" />
        ) : (
          <div className="space-y-3">
            {proposals.map((p) => (
              <ProposalCard key={p.id} proposal={p} />
            ))}
          </div>
        )}
      </div>
    </div>
  )
}
