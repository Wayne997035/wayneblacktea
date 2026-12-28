import { useRef } from 'react'
import i18n from 'i18next'
import { useTranslation } from 'react-i18next'
import { uiLocale } from '../../utils/locale'
import type { PendingProposal, ProposalStatus } from '../../types/api'
import { SourceBadge } from './SourceBadge'
import type { SourceType } from './SourceBadge'
import { ProposalBody } from './ProposalBody'
import { proposalBody, proposalTitle, proposalTypeKey } from '../../utils/proposalDisplay'

interface PendingProposalCardProps {
  proposal: PendingProposal
  onAccept: (id: string) => void
  onReject: (id: string) => void
  isPending: boolean
  error: boolean
  /** [F1224-699] i18n key of a known failure reason */
  errorKey?: string
  /** Whether this card is in batch-select mode */
  selected: boolean
  onSelectChange: (id: string, checked: boolean) => void
  /** Optimistic override for status (used in pending tab after action) */
  optimisticStatus?: ProposalStatus | null
  /** Optimistic resolved timestamp */
  optimisticResolvedAt?: string | null
}

function toSourceType(raw: string | undefined): SourceType {
  const allowed: SourceType[] = ['article', 'til', 'bookmark', 'zettelkasten', 'agent-proposed']
  if (raw && (allowed as string[]).includes(raw)) return raw as SourceType
  return 'agent-proposed'
}

function formatRelativeTime(dateStr: string): string {
  const diff = Date.now() - new Date(dateStr).getTime()
  const minutes = Math.floor(diff / 60_000)
  // [F1224-163]
  if (minutes < 1) return i18n.t('common.justNow')
  const rtf = new Intl.RelativeTimeFormat(uiLocale(), { numeric: 'always', style: 'narrow' })
  if (minutes < 60) return rtf.format(-minutes, 'minute')
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return rtf.format(-hours, 'hour')
  return rtf.format(-Math.floor(hours / 24), 'day')
}

export function PendingProposalCard({
  proposal,
  onAccept,
  onReject,
  isPending,
  error,
  errorKey,
  selected,
  onSelectChange,
  optimisticStatus = null,
  optimisticResolvedAt = null,
}: PendingProposalCardProps) {
  const { t } = useTranslation()
  const dialogRef = useRef<HTMLDialogElement>(null)
  const titleId = `proposal-title-${proposal.id}`
  const checkboxId = `proposal-check-${proposal.id}`

  const sourceType = proposal.payload.source_item_id
    ? toSourceType(proposal.payload.source_item_type)
    : 'agent-proposed'

  // [F1224-332] Name, title and text per type; a title-less card is named by its type.
  const title = proposalTitle(proposal) || t(proposalTypeKey(proposal.type, 'single'))
  const content = proposalBody(proposal, t)
  // The payload is model-written, so tags may be any JSON.
  const rawTags: unknown = proposal.payload.tags
  const tags = Array.isArray(rawTags) ? rawTags.filter((tag): tag is string => typeof tag === 'string') : []

  // Effective status: use optimistic override if present, else proposal.status
  const effectiveStatus: ProposalStatus = optimisticStatus ?? proposal.status

  // Visual state based on effective status
  const isResolved = effectiveStatus === 'accepted' || effectiveStatus === 'rejected'
  const resolvedAt = optimisticResolvedAt ?? proposal.resolved_at

  function openRejectDialog() {
    dialogRef.current?.showModal()
  }

  function handleDialogCancel() {
    dialogRef.current?.close()
  }

  function handleDialogConfirm() {
    dialogRef.current?.close()
    onReject(proposal.id)
  }

  // Border color based on status
  let borderColor = selected ? 'var(--color-border-focus)' : 'var(--color-border)'
  if (effectiveStatus === 'accepted') borderColor = 'var(--color-success)'
  if (effectiveStatus === 'rejected') borderColor = 'var(--color-text-muted)'

  // Left accent border
  let borderLeft = 'none'
  if (effectiveStatus === 'accepted') borderLeft = '3px solid var(--color-success)'
  if (effectiveStatus === 'rejected') borderLeft = '3px solid var(--color-text-muted)'

  return (
    <article
      aria-labelledby={titleId}
      tabIndex={-1}
      // [F1224-754] Resolved here and still listed: the next read drops it.
      data-leaving={optimisticStatus ? '' : undefined}
      className="rounded-md p-4 mb-3 flex gap-3"
      style={{
        background: selected ? 'var(--color-bg-hover)' : 'var(--color-bg-input)',
        border: `1px solid ${borderColor}`,
        borderLeft: borderLeft !== 'none' ? borderLeft : `1px solid ${borderColor}`,
        opacity: isPending ? 0.7 : isResolved ? 0.85 : 1,
        pointerEvents: isPending ? 'none' : undefined,
        transition: 'opacity 150ms ease, background 150ms ease, border-color 150ms ease',
      }}
    >
      {/* Checkbox column — only show for pending cards in batch mode */}
      {!isResolved && (
        // [F1224-756] A 44 px target around the 16 px box on a phone.
        <label className="flex items-start justify-center pt-0.5 shrink-0 min-h-11 min-w-11 sm:min-h-0 sm:min-w-0">
          <input
            id={checkboxId}
            type="checkbox"
            checked={selected}
            onChange={(e) => onSelectChange(proposal.id, e.target.checked)}
            aria-label={t('knowledge.proposals.selectOne', { title })}
            style={{
              width: '16px',
              height: '16px',
              cursor: 'pointer',
              accentColor: 'var(--color-accent-blue)',
            }}
          />
        </label>
      )}

      {/* Card body */}
      <div className="flex-1 min-w-0">
        {/* Source badge + status badge row */}
        <div className="mb-2 flex items-center gap-2 flex-wrap">
          <SourceBadge
            type={sourceType}
            sourceItemId={proposal.payload.source_item_id}
          />
          {/* Status badge for resolved cards */}
          {effectiveStatus === 'accepted' && (
            <span
              className="text-label rounded-full px-2 py-0.5 flex items-center gap-1"
              style={{
                background: 'var(--color-status-active-bg)',
                color: 'var(--color-status-active-text)',
              }}
            >
              {t('proposals.statusBadge.accepted', '✓ Accepted')}
            </span>
          )}
          {effectiveStatus === 'rejected' && (
            <span
              className="text-label rounded-full px-2 py-0.5 flex items-center gap-1"
              style={{
                background: 'var(--color-status-archived-bg)',
                color: 'var(--color-status-archived-text)',
              }}
            >
              {t('proposals.statusBadge.rejected', '✗ Rejected')}
            </span>
          )}
        </div>

        {/* Title */}
        {/* [F1224-641] break-words on every place a title is shown: it can be one long path */}
        <h3
          id={titleId}
          className="text-card-title mb-1 break-words"
          style={{ color: 'var(--color-text-primary)' }}
        >
          {title}
        </h3>

        {/* [F1224-336] Three lines until expanded */}
        <ProposalBody text={content} className="mb-2" />

        {/* Tags */}
        {tags.length > 0 && (
          <div className="flex flex-wrap gap-1 mb-2">
            {tags.map((tag) => (
              <span
                key={tag}
                // [F1224-165] a long tag without spaces is clipped inside the card; hover shows it all
                className="text-label rounded-full px-2 py-0.5 truncate max-w-full"
                title={`#${tag}`}
                style={{
                  background: 'var(--color-bg-hover)',
                  color: 'var(--color-text-muted)',
                }}
              >
                #{tag}
              </span>
            ))}
          </div>
        )}

        {/* Resolved timestamp */}
        {isResolved && resolvedAt && (
          <p
            className="text-caption mb-2"
            style={{ color: 'var(--color-text-muted)' }}
          >
            {t(effectiveStatus === 'accepted' ? 'proposals.statusBadge.accepted' : 'proposals.statusBadge.rejected')} {formatRelativeTime(resolvedAt)}
          </p>
        )}

        {/* Mutation error */}
        {error && (
          <p
            className="text-body-sm mb-2"
            style={{ color: 'var(--color-error)' }}
            role="alert"
          >
            {errorKey
              ? t('knowledge.proposals.notProcessed', { reason: t(errorKey) })
              : t('common.errors.saveFailed') /* [F1224-752] */}
          </p>
        )}

        {/* Action buttons — only shown for pending cards */}
        {!isResolved && (
          <div className="flex justify-end gap-2">
            <button
              type="button"
              data-action="reject"
              onClick={openRejectDialog}
              disabled={isPending}
              aria-busy={isPending}
              className="rounded-md px-4 py-2 text-body-sm transition-colors min-h-11 sm:min-h-0"
              style={{
                background: 'transparent',
                border: '1px solid var(--color-border)',
                color: 'var(--color-text-muted)',
                cursor: isPending ? 'not-allowed' : 'pointer',
              }}
            >
              {t('knowledge.proposals.reject')}
            </button>
            <button
              type="button"
              data-action="accept"
              onClick={() => onAccept(proposal.id)}
              disabled={isPending}
              aria-busy={isPending}
              className="rounded-md px-4 py-2 text-body-sm transition-opacity min-h-11 sm:min-h-0"
              style={{
                background: 'var(--color-accent-blue)',
                color: 'var(--color-bg-base)',
                border: 'none',
                cursor: isPending ? 'not-allowed' : 'pointer',
                opacity: isPending ? 0.6 : 1,
              }}
            >
              {t('knowledge.proposals.accept')}
            </button>
          </div>
        )}
      </div>

      {/* Reject confirmation dialog */}
      <dialog
        ref={dialogRef}
        aria-labelledby={`reject-dialog-title-${proposal.id}`}
        aria-describedby={`reject-dialog-desc-${proposal.id}`}
        style={{ width: '100%', maxWidth: '360px' }}
      >
        <div
          className="rounded-lg p-5"
          style={{
            background: 'var(--color-bg-card)',
            border: '1px solid var(--color-border)',
          }}
        >
          <h3
            id={`reject-dialog-title-${proposal.id}`}
            className="text-card-title mb-2"
            style={{ color: 'var(--color-text-primary)' }}
          >
            {t('knowledge.proposals.confirmReject')}
          </h3>
          <p
            id={`reject-dialog-desc-${proposal.id}`}
            className="text-body-sm mb-4 break-words"
            style={{ color: 'var(--color-text-muted)' }}
          >
            {title}
          </p>
          <div className="flex justify-end gap-2">
            <button
              type="button"
              onClick={handleDialogCancel}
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
              onClick={handleDialogConfirm}
              className="rounded-md px-4 py-2 text-body-sm min-h-11 sm:min-h-0"
              style={{
                background: 'var(--color-error)',
                color: 'var(--color-bg-base)', // [F1224-750]
                border: 'none',
                cursor: 'pointer',
              }}
            >
              {t('knowledge.proposals.reject')}
            </button>
          </div>
        </div>
      </dialog>
    </article>
  )
}
