import { useEffect, useMemo, useRef, useState } from 'react'
import { X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useCreateGoal, useDeleteGoal, useUpdateGoal } from '../../hooks/useGoals'
import { useToastStore } from '../../stores/toastStore'
import type { Goal, GoalStatus } from '../../types/api'
import { focusHeading } from '../../utils/focusHeading'
import { useRefocusOnFailure } from '../../hooks/useRefocusOnFailure'
import { FormField } from '../ui/FormField'
import { inputBaseStyle, inputDateStyle, onInputBlur, onInputFocus } from '../ui/formStyles'

interface GoalModalProps {
  /** When provided, renders in Edit mode pre-filled with entity values. */
  entity?: Goal;
  onClose: () => void;
}

interface FieldErrors {
  title?: string;
  area?: string;
  description?: string;
  dueDate?: string;
}

const TITLE_MAX = 200
const AREA_MAX = 80
const DESCRIPTION_MAX = 2000

const GOAL_STATUSES: GoalStatus[] = ['active', 'completed', 'archived']

function parseDateToInput(dateStr: string | null | undefined): string {
  if (!dateStr) return ''
  const d = new Date(dateStr)
  if (Number.isNaN(d.getTime())) return ''
  return d.toISOString().slice(0, 10)
}

export function GoalModal({ entity, onClose }: GoalModalProps) {
  const { t } = useTranslation()
  const isEdit = entity !== undefined
  const dialogRef = useRef<HTMLDialogElement>(null)
  const titleRef = useRef<HTMLInputElement>(null)
  // Capture the element that opened the dialog so we can restore focus on close
  // (WCAG 2.4.3).
  const triggerRef = useRef<HTMLElement | null>(
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null,
  )
  const { addToast } = useToastStore()
  const createGoal = useCreateGoal()
  const updateGoal = useUpdateGoal()
  const deleteGoal = useDeleteGoal()
  const isDeleting = deleteGoal.isPending
  const deleteRef = useRefocusOnFailure(deleteGoal.isError) // [F1224-646]

  // Initial values derived from entity (Edit) or defaults (Create)
  const initial = useMemo(
    () => ({
      title: entity?.title ?? '',
      area: entity?.area ?? '',
      description: entity?.description ?? '',
      status: (entity?.status ?? 'active') as GoalStatus,
      dueDate: parseDateToInput(entity?.due_date),
    }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [], // intentionally empty — initial values are snapshot at mount
  )

  const [title, setTitle] = useState(initial.title)
  const [area, setArea] = useState(initial.area)
  const [description, setDescription] = useState(initial.description)
  const [status, setStatus] = useState<GoalStatus>(initial.status)
  const [dueDate, setDueDate] = useState(initial.dueDate)
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({})
  const [globalError, setGlobalError] = useState('')

  const isDirty = isEdit
    ? title !== initial.title ||
      area !== initial.area ||
      description !== initial.description ||
      status !== initial.status ||
      dueDate !== initial.dueDate
    : title.length > 0 ||
      area.length > 0 ||
      description.length > 0 ||
      dueDate.length > 0

  // Capture latest dirty in a ref so the dialog cancel handler always sees fresh state.
  const isDirtyRef = useRef(isDirty)
  isDirtyRef.current = isDirty

  const isPending = isEdit ? updateGoal.isPending : createGoal.isPending
  const saveRef = useRefocusOnFailure(isEdit ? updateGoal.isError : createGoal.isError)

  useEffect(() => {
    const dialog = dialogRef.current
    if (!dialog) return
    dialog.showModal()
    const handleClose = () => {
      // Restore focus to the trigger (WCAG 2.4.3) before notifying parent.
      const trigger = triggerRef.current
      if (trigger && document.contains(trigger)) {
        trigger.focus()
      }
      onClose()
    }
    dialog.addEventListener('close', handleClose)
    const onCancel = (e: Event) => {
      if (!isDirtyRef.current) return
      e.preventDefault()
      if (window.confirm(t('common.errors.unsavedChanges'))) {
        dialog.close()
      }
    }
    dialog.addEventListener('cancel', onCancel)
    return () => {
      dialog.removeEventListener('close', handleClose)
      dialog.removeEventListener('cancel', onCancel)
    }
  }, [onClose, t])

  // [F1224-701] Once, after the effect above: showModal() moves the focus to the first
  // control (the close button), after React's autoFocus has already run.
  useEffect(() => {
    titleRef.current?.focus()
  }, [])

  function validate(): FieldErrors {
    const errs: FieldErrors = {}
    const trimmedTitle = title.trim()
    if (!trimmedTitle) {
      errs.title = t('goals.modal.errors.titleRequired')
    } else if (trimmedTitle.length > TITLE_MAX) {
      errs.title = t('goals.modal.errors.titleTooLong')
    }
    // [F1224-700] A goal always has an area: the server refuses a new one without it.
    if (!area.trim()) {
      errs.area = t('goals.modal.errors.areaRequired')
    } else if (area.trim().length > AREA_MAX) {
      errs.area = t('goals.modal.errors.areaTooLong')
    }
    if (description.trim().length > DESCRIPTION_MAX) {
      errs.description = t('goals.modal.errors.descriptionTooLong')
    }
    if (dueDate) {
      const parsed = new Date(dueDate)
      if (Number.isNaN(parsed.getTime())) {
        errs.dueDate = t('goals.modal.errors.dateInvalid')
      }
    }
    return errs
  }

  function attemptClose() {
    if (!isDirtyRef.current) {
      dialogRef.current?.close()
      return
    }
    if (window.confirm(t('common.errors.unsavedChanges'))) {
      dialogRef.current?.close()
    }
  }

  function mapServerError(err: unknown): string {
    if (err instanceof Error) {
      if (err.message.startsWith('429')) return t('common.errors.rateLimited')
      if (err.message.startsWith('400')) return t('common.errors.invalidInput')
    }
    return t('common.errors.saveFailed')
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault()
    const errs = validate()
    if (Object.keys(errs).length > 0) {
      setFieldErrors(errs)
      setGlobalError(t('common.errors.invalidInput'))
      return
    }
    setFieldErrors({})
    setGlobalError('')

    const payload = {
      title: title.trim(),
      area: area.trim(),
      description: description.trim() || undefined,
      due_date: dueDate ? new Date(dueDate).toISOString() : null,
    }

    try {
      if (isEdit && entity) {
        await updateGoal.mutateAsync({
          id: entity.id,
          ...payload,
          description: description.trim() || null,
          status,
        })
        addToast({ type: 'success', message: t('goals.modal.updatedToast') })
      } else {
        await createGoal.mutateAsync(payload)
        addToast({ type: 'success', message: t('goals.modal.createdToast') })
      }
      dialogRef.current?.close()
    } catch (err) {
      setGlobalError(mapServerError(err))
    }
  }

  // [F1224-166] Hard delete: always confirmed, and the dialog stays open when refused.
  async function handleDelete() {
    if (!entity) return
    if (!window.confirm(t('goals.modal.deleteConfirm', { title: entity.title }))) return
    setGlobalError('')
    try {
      await deleteGoal.mutateAsync(entity.id)
      addToast({ type: 'success', message: t('goals.modal.deletedToast') })
      dialogRef.current?.close()
      focusHeading('gtd-goals-heading') // [F1224-644]
    } catch (err) {
      // [F1224-643] 404: it is already gone, so there is nothing to retry.
      if (err instanceof Error && err.message.startsWith('404')) {
        addToast({ type: 'info', message: t('common.errors.alreadyGone') })
        dialogRef.current?.close()
        focusHeading('gtd-goals-heading')
        return
      }
      setGlobalError(mapDeleteError(err))
    }
  }

  function mapDeleteError(err: unknown): string {
    if (err instanceof Error) {
      if (err.message.startsWith('409')) return t('goals.modal.errors.hasProjects')
      if (err.message.startsWith('429')) return t('common.errors.rateLimited')
    }
    return t('common.errors.deleteFailed')
  }

  function handleBackdropClick(e: React.MouseEvent<HTMLDialogElement>) {
    if (e.target === dialogRef.current) {
      attemptClose()
    }
  }

  const descriptionCount = description.length
  const modalTitleId = isEdit ? 'goal-edit-modal-title' : 'goal-create-modal-title'
  const idPrefix = isEdit ? 'goal-edit' : 'goal-create'

  return (
    <dialog
      ref={dialogRef}
      aria-modal="true"
      aria-labelledby={modalTitleId}
      onClick={handleBackdropClick}
      style={{ background: 'transparent' }}
    >
      <div
        className="rounded-xl w-full p-6"
        style={{
          background: 'var(--color-bg-card)',
          border: '1px solid var(--color-border)',
          minWidth: 'min(400px, 90vw)',
          maxWidth: '448px',
        }}
      >
        <div className="flex items-center justify-between mb-5">
          <h2
            id={modalTitleId}
            className="text-section"
            style={{ color: 'var(--color-text-primary)' }}
          >
            {isEdit ? t('goals.modal.titleEdit') : t('goals.modal.titleCreate')}
          </h2>
          <button
            type="button"
            onClick={attemptClose}
            aria-label={t('common.close')}
            className="flex items-center justify-center w-11 h-11 sm:w-8 sm:h-8 rounded-md transition-colors"
            style={{ color: 'var(--color-text-muted)' }}
            onMouseEnter={(e) => { e.currentTarget.style.background = 'var(--color-bg-hover)' }}
            onMouseLeave={(e) => { e.currentTarget.style.background = 'transparent' }}
          >
            <X size={16} aria-hidden="true" />
          </button>
        </div>

        <form
          onSubmit={(e) => { void handleSubmit(e) }}
          className="flex flex-col gap-4"
          noValidate
        >
          <FormField
            id={`${idPrefix}-title`}
            label={t('goals.modal.titleLabel')}
            required
            error={fieldErrors.title}
          >
            <input
              id={`${idPrefix}-title`}
              ref={titleRef}
              type="text"
              autoFocus
              value={title}
              onChange={(e) => {
                setTitle(e.target.value)
                if (fieldErrors.title) {
                  setFieldErrors((prev) => ({ ...prev, title: undefined }))
                }
              }}
              placeholder={t('goals.modal.titlePlaceholder')}
              maxLength={TITLE_MAX}
              aria-required="true"
              aria-describedby={fieldErrors.title ? `${idPrefix}-title-err` : undefined}
              className="w-full min-h-11 sm:min-h-0 rounded-md px-3 py-2 text-body"
              style={inputBaseStyle}
              onFocus={onInputFocus}
              onBlur={onInputBlur}
            />
          </FormField>

          <FormField
            id={`${idPrefix}-area`}
            label={t('goals.modal.areaLabel')}
            required
            error={fieldErrors.area}
          >
            <input
              id={`${idPrefix}-area`}
              type="text"
              value={area}
              onChange={(e) => {
                setArea(e.target.value)
                if (fieldErrors.area) {
                  setFieldErrors((prev) => ({ ...prev, area: undefined }))
                }
              }}
              placeholder={t('goals.modal.areaPlaceholder')}
              maxLength={AREA_MAX}
              aria-required="true"
              aria-invalid={fieldErrors.area ? true : undefined}
              aria-describedby={fieldErrors.area ? `${idPrefix}-area-err` : undefined}
              className="w-full min-h-11 sm:min-h-0 rounded-md px-3 py-2 text-body"
              style={inputBaseStyle}
              onFocus={onInputFocus}
              onBlur={onInputBlur}
            />
          </FormField>

          <FormField
            id={`${idPrefix}-status`}
            label={t('goals.modal.statusLabel')}
          >
            <select
              id={`${idPrefix}-status`}
              value={status}
              onChange={(e) => setStatus(e.target.value as GoalStatus)}
              className="w-full min-h-11 sm:min-h-0 rounded-md px-3 py-2 text-body"
              style={{
                background: 'var(--color-bg-input)',
                border: '1px solid var(--color-border)',
                color: 'var(--color-text-primary)',
              }}
            >
              {GOAL_STATUSES.map((s) => (
                <option key={s} value={s}>
                  {t(`goals.status.${s}`)}
                </option>
              ))}
            </select>
          </FormField>

          <FormField
            id={`${idPrefix}-description`}
            label={t('goals.modal.descriptionLabel')}
            hint={
              descriptionCount > 0
                ? t('common.charCount', { count: descriptionCount, max: DESCRIPTION_MAX })
                : undefined
            }
            error={fieldErrors.description}
          >
            <textarea
              id={`${idPrefix}-description`}
              value={description}
              onChange={(e) => {
                setDescription(e.target.value)
                if (fieldErrors.description) {
                  setFieldErrors((prev) => ({ ...prev, description: undefined }))
                }
              }}
              placeholder={t('goals.modal.descriptionPlaceholder')}
              rows={3}
              maxLength={DESCRIPTION_MAX}
              aria-describedby={
                fieldErrors.description
                  ? `${idPrefix}-description-err`
                  : descriptionCount > 0
                    ? `${idPrefix}-description-hint`
                    : undefined
              }
              className="w-full rounded-md px-3 py-2 text-body resize-none"
              style={inputBaseStyle}
              onFocus={onInputFocus}
              onBlur={onInputBlur}
            />
          </FormField>

          <FormField
            id={`${idPrefix}-due`}
            label={t('goals.modal.targetDateLabel')}
            error={fieldErrors.dueDate}
          >
            <input
              id={`${idPrefix}-due`}
              type="date"
              value={dueDate}
              onChange={(e) => {
                setDueDate(e.target.value)
                if (fieldErrors.dueDate) {
                  setFieldErrors((prev) => ({ ...prev, dueDate: undefined }))
                }
              }}
              aria-describedby={fieldErrors.dueDate ? `${idPrefix}-due-err` : undefined}
              className="w-full min-h-11 sm:min-h-0 rounded-md px-3 py-2 text-body"
              style={inputDateStyle}
            />
          </FormField>

          {globalError && (
            <p
              role="alert"
              className="text-body-sm"
              style={{ color: 'var(--color-error)' }}
            >
              {globalError}
            </p>
          )}

          <div className="flex gap-3 mt-2">
            <button
              type="button"
              onClick={attemptClose}
              className="flex-1 min-h-11 sm:min-h-0 py-2 rounded-md text-body transition-colors"
              style={{
                border: '1px solid var(--color-border)',
                color: 'var(--color-text-muted)',
                background: 'transparent',
              }}
            >
              {t('common.cancel')}
            </button>
            <button
              ref={saveRef}
              type="submit"
              disabled={isPending || isDeleting || (isEdit && !isDirty)}
              className="flex-1 min-h-11 sm:min-h-0 py-2 rounded-md text-body font-medium transition-colors"
              style={{
                background: 'var(--color-accent-blue)',
                color: 'var(--color-bg-base)',
                border: 'none',
                cursor: (isPending || isDeleting || (isEdit && !isDirty)) ? 'not-allowed' : 'pointer',
                opacity: (isPending || isDeleting || (isEdit && !isDirty)) ? 0.7 : 1,
              }}
            >
              {isPending
                ? t('common.submitting')
                : isEdit
                  ? t('goals.modal.submitEdit')
                  : t('goals.modal.submitCreate')}
            </button>
          </div>

          {isEdit && (
            <div className="flex justify-center">
              <button
                ref={deleteRef}
                type="button"
                onClick={() => { void handleDelete() }}
                disabled={isDeleting || isPending}
                className="px-3 rounded-md text-body-sm"
                style={{
                  minHeight: '44px',
                  color: 'var(--color-error)',
                  background: 'transparent',
                  border: 'none',
                  cursor: isDeleting || isPending ? 'not-allowed' : 'pointer',
                  opacity: isDeleting || isPending ? 0.6 : 1,
                }}
              >
                {t('goals.modal.delete')}
              </button>
            </div>
          )}
        </form>
      </div>
    </dialog>
  )
}
