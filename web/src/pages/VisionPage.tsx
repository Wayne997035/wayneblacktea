import { useEffect, useRef, useState } from 'react'
import { Plus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { uiLocale } from '../utils/locale'
import { useVision, useCreateVision, useUpdateVision } from '../hooks/useVision'
import { useRefocusOnFailure } from '../hooks/useRefocusOnFailure'
import { LoadingSkeleton } from '../components/ui/LoadingSkeleton'
import { EmptyState } from '../components/ui/EmptyState'
import type { VisionItemSummary, VisionStatus } from '../types/api'
import { guardEscape } from '../utils/guardEscape'
import { focusIfLost } from '../utils/focusIfLost'

// --- Status configuration ---
// [F1224-162] Every visible string and aria-label on this page comes from vision.*.

const STATUS_TABS: VisionStatus[] = ['open', 'discussing', 'maturing', 'promoted', 'dismissed']

const STATUS_STYLE: Record<VisionStatus, { bg: string; text: string }> = {
  open:       { bg: 'var(--color-status-active-bg)',    text: 'var(--color-status-active-text)' },
  discussing: { bg: 'var(--color-status-on-hold-bg)',   text: 'var(--color-status-on-hold-text)' },
  maturing:   { bg: 'var(--color-accent-blue-bg)', text: 'var(--color-accent-blue)' }, // [F0925-25] fallback dropped, now defined in @theme
  promoted:   { bg: 'var(--color-status-completed-bg)', text: 'var(--color-status-completed-text)' },
  dismissed:  { bg: 'var(--color-status-archived-bg)',  text: 'var(--color-status-archived-text)' },
}

// --- Sub-components ---

interface StatusBadgeProps {
  status: VisionStatus
}

function VisionStatusBadge({ status }: StatusBadgeProps) {
  const { t } = useTranslation()
  const { bg, text } = STATUS_STYLE[status]
  return (
    <span
      className="px-2 py-0.5 rounded-full font-mono whitespace-nowrap uppercase"
      style={{ background: bg, color: text, fontSize: '10px' }}
    >
      {t(`vision.status.${status}`)}
    </span>
  )
}

interface VisionCardProps {
  item: VisionItemSummary
  filter: StatusFilter
}

function VisionCard({ item, filter }: VisionCardProps) {
  const { t } = useTranslation()
  const { mutate: update, isPending } = useUpdateVision()

  function handleStatusChange(e: React.ChangeEvent<HTMLSelectElement>) {
    const select = e.currentTarget
    const status = e.target.value as VisionStatus
    // [F1224-754] On a filtered tab the card leaves with its old status.
    const leaves = filter !== 'all' && status !== filter
    update(
      { id: item.id, data: { status } },
      {
        onSuccess: () =>
          focusIfLost(() => (leaves || !select.isConnected ? document.getElementById('vision-heading') : select)),
        onError: () => focusIfLost(() => select),
      },
    )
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
        <VisionStatusBadge status={item.status} />
        <span className="text-caption shrink-0" style={{ color: 'var(--color-text-muted)' }}>
          {new Date(item.created_at).toLocaleDateString(uiLocale(), {
            month: 'short',
            day: 'numeric',
          })}
        </span>
      </div>

      <p className="text-body font-medium mb-1" style={{ color: 'var(--color-text-primary)' }}>
        {item.title}
      </p>

      {item.why_blocked && (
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
          {item.why_blocked}
        </p>
      )}

      {item.parent_initiative && (
        <p className="text-caption mb-2" style={{ color: 'var(--color-text-muted)' }}>
          {t('vision.initiative', { name: item.parent_initiative })}
        </p>
      )}

      <div className="flex items-center gap-2 mt-3">
        <label
          htmlFor={`status-${item.id}`}
          className="text-caption shrink-0"
          style={{ color: 'var(--color-text-muted)' }}
        >
          {t('vision.statusFieldLabel')}
        </label>
        <select
          id={`status-${item.id}`}
          value={item.status}
          onChange={handleStatusChange}
          disabled={isPending}
          className="rounded-md px-2 py-1 text-body-sm min-h-11 sm:min-h-0"
          style={{
            background: 'var(--color-bg-input)',
            border: '1px solid var(--color-border)',
            color: 'var(--color-text-primary)',
            cursor: isPending ? 'not-allowed' : 'pointer',
            opacity: isPending ? 0.6 : 1,
          }}
          aria-label={t('vision.changeStatusAria', { title: item.title })}
        >
          {STATUS_TABS.map((s) => (
            <option key={s} value={s}>
              {t(`vision.status.${s}`)}
            </option>
          ))}
        </select>
      </div>
    </article>
  )
}

// --- Create form ---

interface CreateVisionFormProps {
  onClose: () => void
}

function CreateVisionForm({ onClose }: CreateVisionFormProps) {
  const { t } = useTranslation()
  const [title, setTitle] = useState('')
  const [whyBlocked, setWhyBlocked] = useState('')
  const [titleError, setTitleError] = useState(false)
  const [whyError, setWhyError] = useState(false)
  const { mutate: create, isPending, isError } = useCreateVision()
  const submitRef = useRefocusOnFailure(isError) // [F1224-704]
  // [F1224-702] The same native dialog as GoalModal.
  const dialogRef = useRef<HTMLDialogElement>(null)
  const triggerRef = useRef<HTMLElement | null>(
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null,
  )
  const isDirtyRef = useRef(false)
  isDirtyRef.current = title.length > 0 || whyBlocked.length > 0

  useEffect(() => {
    const dialog = dialogRef.current
    if (!dialog) return
    dialog.showModal()
    const handleClose = () => {
      const trigger = triggerRef.current
      if (trigger && document.contains(trigger)) {
        trigger.focus()
      }
      onClose()
    }
    const unguard = guardEscape(dialog, () => isDirtyRef.current, () => window.confirm(t('common.errors.unsavedChanges')))
    dialog.addEventListener('close', handleClose)
    return () => {
      dialog.removeEventListener('close', handleClose)
      unguard()
    }
  }, [onClose, t])

  function handleBackdropClick(e: React.MouseEvent<HTMLDialogElement>) {
    if (e.target !== dialogRef.current) return
    if (!isDirtyRef.current || window.confirm(t('common.errors.unsavedChanges'))) {
      dialogRef.current.close()
    }
  }

  function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    let valid = true

    if (!title.trim()) {
      setTitleError(true)
      valid = false
    } else {
      setTitleError(false)
    }

    if (!whyBlocked.trim()) {
      setWhyError(true)
      valid = false
    } else {
      setWhyError(false)
    }

    if (!valid) return

    create(
      { title: title.trim(), why_blocked: whyBlocked.trim() },
      { onSuccess: () => dialogRef.current?.close() },
    )
  }

  const inputStyle: React.CSSProperties = {
    background: 'var(--color-bg-input)',
    border: '1px solid var(--color-border)',
    color: 'var(--color-text-primary)',
  }

  // [F0925-25]
  return (
    <dialog
      ref={dialogRef}
      aria-modal="true"
      aria-labelledby="vision-create-title"
      onClick={handleBackdropClick}
      style={{ background: 'transparent' }}
    >
      <div
        className="rounded-lg p-6 w-full max-w-md"
        style={{
          background: 'var(--color-bg-card)',
          border: '1px solid var(--color-border)',
          minWidth: 'min(400px, 90vw)',
        }}
      >
        <h2
          id="vision-create-title"
          className="text-page-title mb-4"
          style={{ color: 'var(--color-text-primary)' }}
        >
          {t('vision.form.heading')}
        </h2>

        <form onSubmit={handleSubmit} noValidate>
          <div className="mb-4">
            <label
              htmlFor="vision-title"
              className="block text-body-sm mb-1"
              style={{ color: 'var(--color-text-primary)' }}
            >
              {t('vision.form.titleLabel')} <span aria-hidden="true" style={{ color: 'var(--color-error)' }}>*</span>
            </label>
            <input
              id="vision-title"
              type="text"
              value={title}
              onChange={(e) => setTitle(e.target.value)}
              required
              aria-required="true"
              aria-describedby={titleError ? 'vision-title-error' : undefined}
              maxLength={255}
              className="w-full rounded-md px-3 py-2 text-body min-h-11 sm:min-h-0"
              style={inputStyle}
            />
            {titleError && (
              <p id="vision-title-error" className="text-caption mt-1" style={{ color: 'var(--color-error)' }} role="alert">
                {t('vision.form.titleRequired')}
              </p>
            )}
          </div>

          <div className="mb-6">
            <label
              htmlFor="vision-why-blocked"
              className="block text-body-sm mb-1"
              style={{ color: 'var(--color-text-primary)' }}
            >
              {t('vision.form.whyLabel')} <span aria-hidden="true" style={{ color: 'var(--color-error)' }}>*</span>
            </label>
            <textarea
              id="vision-why-blocked"
              value={whyBlocked}
              onChange={(e) => setWhyBlocked(e.target.value)}
              required
              aria-required="true"
              aria-describedby={whyError ? 'vision-why-error' : undefined}
              rows={4}
              maxLength={2000}
              className="w-full rounded-md px-3 py-2 text-body resize-none min-h-11 sm:min-h-0"
              style={inputStyle}
              placeholder={t('vision.form.whyPlaceholder')}
            />
            {whyError && (
              <p id="vision-why-error" className="text-caption mt-1" style={{ color: 'var(--color-error)' }} role="alert">
                {t('vision.form.whyRequired')}
              </p>
            )}
          </div>

          {isError && (
            <p role="alert" className="text-body-sm mb-4" style={{ color: 'var(--color-error)' }}>
              {t('common.errors.saveFailed')}
            </p>
          )}

          <div className="flex justify-end gap-3">
            <button
              type="button"
              onClick={() => dialogRef.current?.close()}
              className="px-4 py-2 rounded-md text-body-sm min-h-11 sm:min-h-0"
              style={{
                background: 'var(--color-bg-input)',
                border: '1px solid var(--color-border)',
                color: 'var(--color-text-muted)',
                cursor: 'pointer',
              }}
            >
              {t('common.cancel')}
            </button>
            <button
              ref={submitRef}
              type="submit"
              disabled={isPending}
              className="px-4 py-2 rounded-md text-body-sm min-h-11 sm:min-h-0"
              style={{
                background: 'var(--color-accent-blue)',
                color: 'var(--color-bg-base)',
                border: 'none',
                cursor: isPending ? 'not-allowed' : 'pointer',
                opacity: isPending ? 0.6 : 1,
              }}
            >
              {isPending ? t('vision.form.creating') : t('vision.form.create')}
            </button>
          </div>
        </form>
      </div>
    </dialog>
  )
}

// --- Page ---

type StatusFilter = VisionStatus | 'all'

const FILTER_TABS: StatusFilter[] = ['all', ...STATUS_TABS]

export function VisionPage() {
  const { t } = useTranslation()
  const [activeTab, setActiveTab] = useState<StatusFilter>('all')
  const [showCreate, setShowCreate] = useState(false)
  const newButtonRef = useRef<HTMLButtonElement>(null)

  const { data: items, isLoading, isError } = useVision(
    activeTab === 'all' ? undefined : activeTab,
  )

  return (
    <div className="p-6 max-w-[900px] mx-auto">
      <div className="flex items-center justify-between mb-4">
        <h1 id="vision-heading" tabIndex={-1} className="text-page-title" style={{ color: 'var(--color-text-primary)' }}>
          {t('vision.title')}
        </h1>
        <button
          ref={newButtonRef}
          type="button"
          onClick={() => setShowCreate(true)}
          className="flex items-center gap-2 px-4 py-2 rounded-md text-body-sm transition-colors min-h-11 sm:min-h-0"
          style={{
            background: 'var(--color-accent-blue)',
            color: 'var(--color-bg-base)',
            border: 'none',
            cursor: 'pointer',
          }}
          aria-label={t('vision.newAria')}
        >
          <Plus size={14} aria-hidden="true" />
          {t('vision.new')}
        </button>
      </div>

      {/* Status tabs */}
      <div
        role="tablist"
        aria-label={t('vision.filterLabel')}
        className="flex flex-wrap gap-1 mb-6 p-1 rounded-lg"
        style={{
          background: 'var(--color-bg-card)',
          border: '1px solid var(--color-border)',
          width: 'fit-content',
        }}
      >
        {FILTER_TABS.map((tab) => (
          <button
            key={tab}
            id={`vision-tab-${tab}`}
            type="button"
            role="tab"
            aria-selected={activeTab === tab}
            aria-controls="vision-tabpanel"
            onClick={() => setActiveTab(tab)}
            className="px-4 py-1.5 rounded-md text-body-sm transition-colors min-h-11 sm:min-h-0"
            style={{
              background: activeTab === tab ? 'var(--color-accent-blue)' : 'transparent',
              color: activeTab === tab ? 'var(--color-bg-base)' : 'var(--color-text-muted)',
              border: 'none',
              cursor: 'pointer',
            }}
          >
            {tab === 'all' ? t('vision.tabs.all') : t(`vision.status.${tab}`)}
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
          {t('vision.loadFailed')}
        </div>
      )}

      <div id="vision-tabpanel" role="tabpanel" aria-labelledby={`vision-tab-${activeTab}`}>
        {isLoading ? (
          <div className="space-y-3">
            {Array.from({ length: 4 }, (_, i) => (
              <LoadingSkeleton key={i} className="h-24 w-full" />
            ))}
          </div>
        ) : !items || items.length === 0 ? (
          // [F1224-753]
          isError ? null : <EmptyState messageKey="vision.empty" />
        ) : (
          <div className="space-y-3">
            {items.map((item) => (
              <VisionCard key={item.id} item={item} filter={activeTab} />
            ))}
          </div>
        )}
      </div>

      {showCreate && (
        <CreateVisionForm
          onClose={() => {
            setShowCreate(false)
            focusIfLost(() => newButtonRef.current) // [F1224-754]
          }}
        />
      )}
    </div>
  )
}
