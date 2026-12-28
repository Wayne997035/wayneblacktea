import { useState, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { useSearchParams } from 'react-router-dom'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { usePendingProposals, useAllProposals } from '../../hooks/usePendingProposals'
import { useResolveProposal } from '../../hooks/useResolveProposal'
import { useConfirmBatchProposals } from '../../hooks/useConfirmBatchProposals'
import { useToastStore } from '../../stores/toastStore'
import { LoadingSkeleton } from '../ui/LoadingSkeleton'
import { PendingProposalCard } from './PendingProposalCard'
import { PROPOSAL_TYPE_ORDER, isKnownProposalType, proposalTypeKey } from '../../utils/proposalDisplay'
import { ALREADY_RESOLVED_KEY, batchFailureKey, confirmFailureKey } from '../../utils/batchFailure'
import { focusIfLost, neighbourCard } from '../../utils/focusIfLost'
import { reachesTypeLimit } from '../../utils/proposalLimit'
import type { PendingProposal, ProposalType, ProposalStatus } from '../../types/api'

// ----- types -----

// [F1224-332] "other" collects the types this build does not know.
type GroupKey = ProposalType | 'other'

// Optimistic override: tracks cards that have been acted on in "pending" tab
interface OptimisticResolution {
  status: ProposalStatus
  resolvedAt: string
}

// ----- helpers -----

const GROUP_ORDER: GroupKey[] = [...PROPOSAL_TYPE_ORDER, 'other']

// [F1224-642] Order the reasons are listed in after a batch.
// [F1224-699] with the two concept reasons.
const FAILURE_ORDER = [
  'projectNameTaken', 'goalMissing', 'conceptMissing', 'conceptChanged', 'alreadyResolved', 'other',
]
  .map((reason) => `knowledge.proposals.batchFailure.${reason}`)

const VALID_STATUSES = ['pending', 'accepted', 'rejected', 'all'] as const
type TabStatus = typeof VALID_STATUSES[number]

function isValidStatus(s: string | null): s is TabStatus {
  return VALID_STATUSES.includes(s as TabStatus)
}

function groupByType(proposals: PendingProposal[]): Map<GroupKey, PendingProposal[]> {
  const result = new Map<GroupKey, PendingProposal[]>()
  for (const p of proposals) {
    const key: GroupKey = isKnownProposalType(p.type) ? p.type : 'other'
    result.set(key, [...(result.get(key) ?? []), p])
  }
  return result
}

// [F1224-754] The heading of KnowledgePage, for when this whole section goes away.
const pageHeading = () => document.getElementById('knowledge-heading')

// ----- component -----

export function PendingProposalsSection() {
  const { t } = useTranslation()
  const { addToast } = useToastStore()

  // URL search param for active tab status
  const [searchParams, setSearchParams] = useSearchParams()
  const rawStatus = searchParams.get('status')
  const activeTab: TabStatus = isValidStatus(rawStatus) ? rawStatus : 'pending'

  function setActiveTab(tab: TabStatus) {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev)
      next.set('status', tab)
      return next
    })
  }

  // [F1224-751] Folded, so a long queue does not push the knowledge list away;
  // an address that names a status is asking for this section.
  const [sectionOpen, setSectionOpen] = useState(() => isValidStatus(rawStatus))

  // Per-type group collapse state
  const [collapsedGroups, setCollapsedGroups] = useState<Set<GroupKey>>(new Set())

  function toggleGroup(key: GroupKey) {
    setCollapsedGroups((prev) => {
      const next = new Set(prev)
      if (!next.delete(key)) next.add(key)
      return next
    })
  }

  // Single-item pending state
  const [pendingId, setPendingId] = useState<string | null>(null)
  // [F1224-699] The card that failed, with the reason's i18n key when it is a known one.
  const [failure, setFailure] = useState<{ id: string; key?: string } | null>(null)

  // Optimistic resolutions: id -> { status, resolvedAt } for cards acted on in pending tab
  const [optimisticResolutions, setOptimisticResolutions] = useState<
    Map<string, OptimisticResolution>
  >(new Map())

  // Batch selection
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set())

  // Batch confirm dialog (for batch >= 5)
  const batchDialogRef = useRef<HTMLDialogElement>(null)
  // [F1224-754] Places the focus can go back to.
  const headerRef = useRef<HTMLButtonElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const acceptBarRef = useRef<HTMLButtonElement>(null)
  const rejectBarRef = useRef<HTMLButtonElement>(null)
  const [pendingBatchAction, setPendingBatchAction] = useState<'accept' | 'reject' | null>(null)

  // For pending tab: use the original hook (no regression)
  const pendingQuery = usePendingProposals()

  // For other tabs: use the new hook that supports status filtering
  const allQuery = useAllProposals(activeTab)

  const isLoading = activeTab === 'pending' ? pendingQuery.isLoading : allQuery.isLoading
  const isError = activeTab === 'pending' ? pendingQuery.isError : allQuery.isError
  const refetch = activeTab === 'pending' ? pendingQuery.refetch : allQuery.refetch

  // Raw proposals from the query
  const rawProposals: PendingProposal[] = activeTab === 'pending'
    ? (pendingQuery.data ?? [])
    : (allQuery.data ?? [])

  // In the pending tab, merge optimistic resolutions into the card list
  // Cards stay visible but show their new accepted/rejected state
  const proposals: PendingProposal[] = activeTab === 'pending'
    ? rawProposals.map((p) => {
        const override = optimisticResolutions.get(p.id)
        if (override) {
          return { ...p, status: override.status, resolved_at: override.resolvedAt }
        }
        return p
      })
    : rawProposals

  const resolveMutation = useResolveProposal()
  const batchMutation = useConfirmBatchProposals()

  // Tab counts: for pending tab use raw pending count; for others use query data
  const pendingCount = pendingQuery.data?.length ?? 0
  const acceptedCount = activeTab === 'accepted' ? rawProposals.length : null
  const rejectedCount = activeTab === 'rejected' ? rawProposals.length : null
  const allCount = activeTab === 'all' ? rawProposals.length : null

  // Only render when there's something to show
  if (!isLoading && !isError && proposals.length === 0 && activeTab === 'pending') {
    return null
  }

  const grouped = groupByType(proposals)

  // --- Selection helpers ---

  function toggleSelect(id: string, checked: boolean) {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      if (checked) next.add(id)
      else next.delete(id)
      return next
    })
  }

  function toggleSelectAll() {
    // Only allow selecting cards that are still pending
    const selectablePending = proposals.filter((p) => {
      const override = optimisticResolutions.get(p.id)
      return !override
    })
    if (selectedIds.size === selectablePending.length && selectablePending.length > 0) {
      setSelectedIds(new Set())
    } else {
      setSelectedIds(new Set(selectablePending.map((p) => p.id)))
    }
  }

  function selectAllOfType(type: ProposalType) {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      for (const p of grouped.get(type) ?? []) {
        if (!optimisticResolutions.has(p.id)) next.add(p.id)
      }
      return next
    })
  }

  function selectAllAutoSource() {
    setSelectedIds((prev) => {
      const next = new Set(prev)
      for (const p of proposals) {
        const sourceItemId = p.type === 'concept' ? p.payload.source_item_id : undefined
        if (!sourceItemId && !optimisticResolutions.has(p.id)) next.add(p.id)
      }
      return next
    })
  }

  // Cards still pending (not yet acted on)
  const selectablePendingCount = proposals.filter((p) => !optimisticResolutions.has(p.id)).length
  const allSelected = selectablePendingCount > 0 && selectedIds.size === selectablePendingCount
  const someSelected = selectedIds.size > 0 && !allSelected
  const selectedCount = selectedIds.size

  // [F1224-754] With nothing pending left the section disappears.
  function emptiesSection(gone: Set<string>) {
    return activeTab === 'pending' && !proposals.some((p) => !gone.has(p.id) && !optimisticResolutions.has(p.id))
  }

  // [F1224-754] Where the focus goes after one card. Worked out before the request is sent.
  function focusPlan(id: string, action: 'accept' | 'reject') {
    const card = document.getElementById(`proposal-title-${id}`)?.closest('article') ?? null
    const button = card?.querySelector<HTMLElement>(`[data-action="${action}"]`)
    const next = neighbourCard(listRef.current, card)
    const emptied = emptiesSection(new Set([id]))
    const onward = () => (emptied ? pageHeading() : next?.isConnected ? next : headerRef.current)
    return {
      done: () => focusIfLost(onward),
      failed: (error: Error) =>
        focusIfLost(confirmFailureKey(error) === ALREADY_RESOLVED_KEY ? onward : () => button),
    }
  }

  // --- Single-item actions ---

  function handleAccept(id: string) {
    const focus = focusPlan(id, 'accept')
    setPendingId(id)
    setFailure(null)
    resolveMutation.mutate(
      { id, action: 'accept' },
      {
        onSuccess: () => {
          setPendingId(null)
          setSelectedIds((prev) => { const n = new Set(prev); n.delete(id); return n })
          // Optimistically update card state — keep it visible in pending tab
          setOptimisticResolutions((prev) => {
            const next = new Map(prev)
            next.set(id, { status: 'accepted', resolvedAt: new Date().toISOString() })
            return next
          })
          addToast({ type: 'success', message: t('knowledge.proposals.acceptedToast') })
          // After 3 seconds, show "moved to Accepted tab" toast
          setTimeout(() => {
            addToast({ type: 'info', message: t('proposals.movedToAccepted') })
          }, 3000)
          focus.done()
        },
        onError: (error) => {
          setPendingId(null)
          setFailure({ id, key: confirmFailureKey(error) })
          focus.failed(error)
        },
      },
    )
  }

  function handleReject(id: string) {
    const focus = focusPlan(id, 'reject')
    setPendingId(id)
    setFailure(null)
    resolveMutation.mutate(
      { id, action: 'reject' },
      {
        onSuccess: () => {
          setPendingId(null)
          setSelectedIds((prev) => { const n = new Set(prev); n.delete(id); return n })
          // Optimistically update card state — keep it visible in pending tab
          setOptimisticResolutions((prev) => {
            const next = new Map(prev)
            next.set(id, { status: 'rejected', resolvedAt: new Date().toISOString() })
            return next
          })
          addToast({ type: 'info', message: t('knowledge.proposals.rejectedToast') })
          // After 3 seconds, show "moved to Rejected tab" toast
          setTimeout(() => {
            addToast({ type: 'info', message: t('proposals.movedToRejected') })
          }, 3000)
          focus.done()
        },
        onError: (error) => {
          setPendingId(null)
          setFailure({ id, key: confirmFailureKey(error) })
          focus.failed(error)
        },
      },
    )
  }

  // --- Batch actions ---

  function executeBatch(action: 'accept' | 'reject') {
    const ids = Array.from(selectedIds)
    const bar = () => (action === 'accept' ? acceptBarRef : rejectBarRef).current
    batchMutation.mutate(
      { ids, action },
      {
        // [F1224-164] A 200 can carry per-row failures: each card takes its own result.
        onSuccess: (data) => {
          const results = data.results ?? []
          const okIds = results.filter((r) => r.ok === true).map((r) => r.id)
          const failed = results.filter((r) => !r.ok && !r.skipped)
          const now = new Date().toISOString()
          setOptimisticResolutions((prev) => {
            const next = new Map(prev)
            for (const id of okIds) {
              next.set(id, { status: action === 'accept' ? 'accepted' : 'rejected', resolvedAt: now })
            }
            return next
          })
          // Failed rows stay selected so the user can retry them.
          setSelectedIds(new Set(failed.map((r) => r.id)))
          if (okIds.length > 0) {
            const count = okIds.length
            const msg = action === 'accept'
              ? t('knowledge.proposals.batchAcceptedToast', { count, defaultValue: `${count} proposals accepted` })
              : t('knowledge.proposals.batchRejectedToast', { count, defaultValue: `${count} proposals rejected` })
            addToast({ type: action === 'accept' ? 'success' : 'info', message: msg })
          }
          // [F1224-642] One toast with the total and every reason, then one for skipped rows.
          if (failed.length > 0) {
            const reasons = failed.map((r) => batchFailureKey(r.error))
            const lines = FAILURE_ORDER.flatMap((key) => {
              const count = reasons.filter((reason) => reason === key).length
              return count > 0 ? [t('knowledge.proposals.batchFailureLine', { reason: t(key), count })] : []
            })
            addToast({
              type: 'error',
              message: [t('knowledge.proposals.batchFailedToast', { count: failed.length }), ...lines].join(''),
            })
          }
          const skipped = results.filter((r) => r.skipped).length
          if (skipped > 0) {
            addToast({ type: 'info', message: t('knowledge.proposals.batchSkippedToast', { count: skipped }) })
          }
          // [F1224-754] Skipped and already handled rows are gone on the next read too.
          const gone = results.filter((r) => r.ok || r.skipped || batchFailureKey(r.error) === ALREADY_RESOLVED_KEY)
          const emptied = emptiesSection(new Set(gone.map((r) => r.id)))
          focusIfLost(() => (emptied ? pageHeading() : bar() ?? headerRef.current))
        },
        onError: () => {
          addToast({ type: 'error', message: t('common.errors.saveFailed') }) // [F1224-752]
          focusIfLost(bar) // [F1224-754]
        },
      },
    )
    setPendingBatchAction(null)
    batchDialogRef.current?.close()
  }

  function handleBatchAction(action: 'accept' | 'reject') {
    if (selectedCount >= 5) {
      setPendingBatchAction(action)
      batchDialogRef.current?.showModal()
    } else {
      executeBatch(action)
    }
  }

  function handleBatchDialogConfirm() {
    if (pendingBatchAction) executeBatch(pendingBatchAction)
  }

  function handleBatchDialogCancel() {
    setPendingBatchAction(null)
    batchDialogRef.current?.close()
  }

  // --- Source summary counts ---
  const articleCount = proposals.filter((p) => p.type === 'concept' && p.payload.source_item_type === 'article').length
  const agentCount = proposals.filter((p) => {
    if (p.type === 'concept' || p.type === 'knowledge') return !p.payload.source_item_id
    return false
  }).length

  const countLabel = isLoading
    ? '…'
    : t('knowledge.proposals.awaiting', { count: pendingCount })

  // [F1224-755] The pending list is not cut; the other three are.
  const cut = activeTab !== 'pending' && reachesTypeLimit(rawProposals)

  // Folded, the title row carries the count whichever tab is selected.
  const showSummary = !sectionOpen || activeTab === 'pending'

  // Tab definitions
  const tabs: { key: TabStatus; labelKey: string; count: number | null }[] = [
    { key: 'pending', labelKey: 'proposals.tabs.pending', count: pendingCount },
    { key: 'accepted', labelKey: 'proposals.tabs.accepted', count: acceptedCount },
    { key: 'rejected', labelKey: 'proposals.tabs.rejected', count: rejectedCount },
    { key: 'all', labelKey: 'proposals.tabs.all', count: allCount },
  ]

  return (
    <section
      aria-labelledby="proposals-heading"
      className="rounded-lg p-5 mb-6"
      style={{
        background: 'var(--color-bg-card)',
        border: '1px solid var(--color-border)',
        position: 'relative',
      }}
    >
      {/* [F1224-751] Section header: the whole row folds and unfolds the section */}
      <h2 id="proposals-heading" className="text-label" style={{ color: 'var(--color-text-muted)' }}>
        <button
          ref={headerRef}
          type="button"
          onClick={() => setSectionOpen((open) => !open)}
          aria-expanded={sectionOpen}
          aria-controls="proposals-list"
          className="flex items-center gap-2 flex-wrap w-full min-h-11 text-left rounded"
          style={{ background: 'transparent', border: 'none', cursor: 'pointer', padding: 0, font: 'inherit', textTransform: 'inherit', letterSpacing: 'inherit', color: 'inherit' }}
        >
          <span>{t('knowledge.proposals.sectionTitle')}</span>
          {showSummary && (
            <span
              className="rounded-full px-2 py-0.5"
              style={isError
                ? { background: 'var(--color-error-bg)', color: 'var(--color-error)' }
                : { background: 'var(--color-status-on-hold-bg)', color: 'var(--color-status-on-hold-text)' }}
            >
              {isError ? t('error.loadFailed') : countLabel}
            </span>
          )}
          {/* Source summary (only on pending tab) */}
          {!isLoading && !isError && activeTab === 'pending' && proposals.length > 0 && (
            <span className="text-caption normal-case" style={{ letterSpacing: 'normal' }}>
              {articleCount > 0 && t('knowledge.proposals.fromArticles', { count: articleCount })}
              {articleCount > 0 && agentCount > 0 && ' / '}
              {agentCount > 0 && t('knowledge.proposals.agentProposed', { count: agentCount })}
            </span>
          )}
          {sectionOpen
            ? <ChevronDown size={14} aria-hidden="true" className="ml-auto shrink-0" />
            : <ChevronRight size={14} aria-hidden="true" className="ml-auto shrink-0" />}
        </button>
      </h2>

      <div id="proposals-list" ref={listRef}>
        {sectionOpen && (
          <>
      {/* Status tabs */}
      <div
        role="tablist"
        aria-label={t('knowledge.proposals.statusTabs')}
        className="flex gap-1 mt-3 mb-4 flex-wrap"
      >
        {tabs.map((tab) => {
          const isActive = activeTab === tab.key
          return (
            <button
              key={tab.key}
              role="tab"
              type="button"
              aria-selected={isActive}
              onClick={() => setActiveTab(tab.key)}
              className="rounded-md px-3 py-1.5 text-body-sm transition-colors flex items-center gap-1.5 min-h-11 sm:min-h-0"
              style={{
                background: isActive ? 'var(--color-accent-fill)' : 'var(--color-bg-hover)',
                color: isActive ? 'var(--color-bg-base)' : 'var(--color-text-muted)',
                border: 'none',
                cursor: 'pointer',
                fontWeight: isActive ? 600 : 400,
              }}
            >
              {t(tab.labelKey)}
              {tab.count !== null && (
                <span
                  className="text-label rounded-full px-1.5 py-0.5"
                  style={{
                    background: isActive ? 'var(--color-overlay-20)' : 'var(--color-bg-input)', // [F0925-25]
                    color: isActive ? 'var(--color-bg-base)' : 'var(--color-text-muted)',
                    minWidth: '20px',
                    textAlign: 'center',
                  }}
                >
                  {tab.count}
                  {cut && isActive && '+'}
                </span>
              )}
            </button>
          )
        })}
      </div>

      {/* Body */}
          {isLoading ? (
            <div className="grid gap-3">
              <LoadingSkeleton className="h-32 w-full" />
              <LoadingSkeleton className="h-32 w-full" />
            </div>
          ) : isError ? (
            <div
              className="rounded-md p-3 text-body-sm flex items-center justify-between"
              style={{
                background: 'var(--color-error-bg)', // [F0925-25]
                border: '1px solid var(--color-error)',
                color: 'var(--color-error)',
              }}
              role="alert"
            >
              <span>{t('error.loadFailed')}</span>
              <button
                type="button"
                onClick={() => void refetch()}
                className="rounded px-2 py-1 text-body-sm transition-opacity hover:opacity-80 min-h-11 sm:min-h-0"
                style={{
                  background: 'var(--color-error)',
                  color: 'var(--color-bg-base)', // [F1224-750]
                  border: 'none',
                  cursor: 'pointer',
                }}
              >
                {t('common.retry')}
              </button>
            </div>
          ) : proposals.length === 0 ? (
            <div
              className="text-body-sm py-6 text-center"
              style={{ color: 'var(--color-text-muted)' }}
            >
              {activeTab === 'pending' ? t('knowledge.proposals.awaiting', { count: 0 }) : t('common.empty')}
            </div>
          ) : (
            <>
              {/* Batch toolbar — only show in pending tab */}
              {activeTab === 'pending' && (
                <div className="flex items-center gap-3 mb-4 flex-wrap">
                  {/* Select all checkbox */}
                  <label className="flex items-center gap-2 text-body-sm min-h-11 sm:min-h-0" style={{ color: 'var(--color-text-muted)', cursor: 'pointer' }}>
                    <input
                      type="checkbox"
                      checked={allSelected}
                      ref={(el) => {
                        if (el) el.indeterminate = someSelected
                      }}
                      onChange={toggleSelectAll}
                      aria-label={t('knowledge.proposals.selectAllAria')}
                      style={{
                        width: '16px',
                        height: '16px',
                        cursor: 'pointer',
                        accentColor: 'var(--color-accent-blue)',
                      }}
                    />
                    {t('knowledge.proposals.selectAll')}
                  </label>

                  {/* Quick filters */}
                  <button
                    type="button"
                    onClick={() => selectAllOfType('concept')}
                    className="rounded px-2 py-0.5 text-label transition-opacity hover:opacity-80 min-h-11 sm:min-h-0"
                    style={{
                      background: 'var(--color-bg-hover)',
                      border: '1px solid var(--color-border)',
                      color: 'var(--color-text-muted)',
                      cursor: 'pointer',
                    }}
                  >
                    {t('knowledge.proposals.allConcepts')}
                  </button>
                  <button
                    type="button"
                    onClick={selectAllAutoSource}
                    className="rounded px-2 py-0.5 text-label transition-opacity hover:opacity-80 min-h-11 sm:min-h-0"
                    style={{
                      background: 'var(--color-bg-hover)',
                      border: '1px solid var(--color-border)',
                      color: 'var(--color-text-muted)',
                      cursor: 'pointer',
                    }}
                  >
                    {t('knowledge.proposals.allAgentProposed')}
                  </button>
                </div>
              )}

              {/* [F1224-755] */}
              {cut && (
                <p className="text-body-sm mb-3" style={{ color: 'var(--color-text-muted)' }}>
                  {t('proposals.truncated')}
                </p>
              )}

              {/* Groups by type */}
              {GROUP_ORDER.map((type) => {
                const group = grouped.get(type) ?? []
                if (group.length === 0) return null
                const isGroupCollapsed = collapsedGroups.has(type)

                return (
                  <div key={type} className="mb-4">
                    {/* Group header */}
                    <button
                      type="button"
                      onClick={() => toggleGroup(type)}
                      aria-expanded={!isGroupCollapsed}
                      className="flex items-center gap-2 mb-2 w-full text-left min-h-11 sm:min-h-0"
                      style={{
                        background: 'transparent',
                        border: 'none',
                        cursor: 'pointer',
                        padding: '0',
                      }}
                    >
                      {isGroupCollapsed
                        ? <ChevronRight size={12} aria-hidden="true" style={{ color: 'var(--color-text-muted)' }} />
                        : <ChevronDown size={12} aria-hidden="true" style={{ color: 'var(--color-text-muted)' }} />}
                      <span
                        className="text-label"
                        style={{ color: 'var(--color-text-muted)' }}
                      >
                        {t(proposalTypeKey(type, 'group'))}
                      </span>
                      <span
                        className="text-label rounded-full px-2 py-0.5"
                        style={{
                          background: 'var(--color-bg-hover)',
                          color: 'var(--color-text-muted)',
                        }}
                      >
                        {group.length}
                      </span>
                    </button>

                    {/* Group cards */}
                    {!isGroupCollapsed && group.map((p) => {
                      const optimistic = optimisticResolutions.get(p.id)
                      return (
                        <PendingProposalCard
                          key={p.id}
                          proposal={p}
                          onAccept={handleAccept}
                          onReject={handleReject}
                          isPending={pendingId === p.id}
                          error={failure?.id === p.id}
                          errorKey={failure?.id === p.id ? failure.key : undefined}
                          selected={selectedIds.has(p.id)}
                          onSelectChange={toggleSelect}
                          optimisticStatus={optimistic?.status ?? null}
                          optimisticResolvedAt={optimistic?.resolvedAt ?? null}
                        />
                      )
                    })}
                  </div>
                )
              })}
            </>
          )}
          </>
        )}
      </div>

      {/* Footer sticky bar — shown when items are selected */}
      {selectedCount > 0 && sectionOpen && !isLoading && !isError && activeTab === 'pending' && (
        <div
          className="sticky bottom-0 flex items-center justify-between gap-3 mt-4 rounded-md px-4 py-3"
          style={{
            background: 'var(--color-bg-overlay)',
            border: '1px solid var(--color-border)',
            backdropFilter: 'blur(8px)',
          }}
          aria-live="polite"
          aria-atomic="true"
        >
          <span className="text-body-sm" style={{ color: 'var(--color-text-muted)' }}>
            {t('knowledge.proposals.selectedCount', { count: selectedCount })}
          </span>
          <div className="flex gap-2">
            <button
              type="button"
              ref={rejectBarRef}
              onClick={() => handleBatchAction('reject')}
              disabled={batchMutation.isPending}
              className="rounded-md px-4 py-2 text-body-sm transition-opacity min-h-11 sm:min-h-0"
              style={{
                background: 'transparent',
                border: '1px solid var(--color-error)',
                color: 'var(--color-error)',
                cursor: batchMutation.isPending ? 'not-allowed' : 'pointer',
                opacity: batchMutation.isPending ? 0.6 : 1,
              }}
            >
              {t('knowledge.proposals.rejectCount', { count: selectedCount })}
            </button>
            <button
              type="button"
              ref={acceptBarRef}
              onClick={() => handleBatchAction('accept')}
              disabled={batchMutation.isPending}
              className="rounded-md px-4 py-2 text-body-sm transition-opacity min-h-11 sm:min-h-0"
              style={{
                background: 'var(--color-accent-fill)',
                color: 'var(--color-bg-base)',
                border: 'none',
                cursor: batchMutation.isPending ? 'not-allowed' : 'pointer',
                opacity: batchMutation.isPending ? 0.6 : 1,
              }}
            >
              {t('knowledge.proposals.acceptCount', { count: selectedCount })}
            </button>
          </div>
        </div>
      )}

      {/* Batch confirm dialog (shown when selecting >= 5 items) */}
      <dialog
        ref={batchDialogRef}
        aria-labelledby="batch-dialog-title"
        aria-describedby="batch-dialog-desc"
        style={{ width: '100%', maxWidth: '400px' }}
      >
        <div
          className="rounded-lg p-5"
          style={{
            background: 'var(--color-bg-card)',
            border: '1px solid var(--color-border)',
          }}
        >
          <h3
            id="batch-dialog-title"
            className="text-card-title mb-2"
            style={{ color: 'var(--color-text-primary)' }}
          >
            {/* [F1224-335] */}
            {pendingBatchAction === 'accept'
              ? t('knowledge.proposals.batchAcceptTitle', { count: selectedCount })
              : t('knowledge.proposals.batchRejectTitle', { count: selectedCount })}
          </h3>
          <p
            id="batch-dialog-desc"
            className="text-body-sm mb-4"
            style={{ color: 'var(--color-text-muted)' }}
          >
            {pendingBatchAction === 'accept'
              ? t('knowledge.proposals.batchAcceptDesc')
              : t('knowledge.proposals.batchRejectDesc')}
          </p>
          <div className="flex justify-end gap-2">
            <button
              type="button"
              onClick={handleBatchDialogCancel}
              className="rounded-md px-4 py-2 text-body-sm min-h-11 sm:min-h-0"
              style={{
                background: 'transparent',
                border: '1px solid var(--color-border)',
                color: 'var(--color-text-muted)',
                cursor: 'pointer',
              }}
            >
              {t('common.cancel')}
            </button>
            <button
              type="button"
              onClick={handleBatchDialogConfirm}
              className="rounded-md px-4 py-2 text-body-sm min-h-11 sm:min-h-0"
              style={{
                background: pendingBatchAction === 'accept'
                  ? 'var(--color-accent-fill)' // [F1224-784]
                  : 'var(--color-error)',
                color: 'var(--color-bg-base)', // [F1224-750]
                border: 'none',
                cursor: 'pointer',
              }}
            >
              {pendingBatchAction === 'accept'
                ? t('knowledge.proposals.batchAcceptConfirm')
                : t('knowledge.proposals.batchRejectConfirm')}
            </button>
          </div>
        </div>
      </dialog>
    </section>
  )
}
