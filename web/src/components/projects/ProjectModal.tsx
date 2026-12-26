import { useEffect, useMemo, useRef, useState } from 'react'
import { X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useCreateProject, useDeleteProject, useUpdateProject } from '../../hooks/useProjects'
import { useToastStore } from '../../stores/toastStore'
import type { Goal, Project, ProjectStatus } from '../../types/api'
import { focusHeading } from '../../utils/focusHeading'
import { useRefocusOnFailure } from '../../hooks/useRefocusOnFailure'
import { FormField } from '../ui/FormField'
import { inputBaseStyle, onInputBlur, onInputFocus } from '../ui/formStyles'

interface ProjectModalProps {
  goals: Goal[];
  /** When provided, renders in Edit mode pre-filled with entity values. */
  entity?: Project;
  onClose: () => void;
  /** [F1224-167] Called after the project was deleted, for pages that must leave it. */
  onDeleted?: () => void
}

interface FieldErrors {
  title?: string;
  name?: string;
  area?: string;
  description?: string;
}

const TITLE_MAX = 200
const NAME_MAX = 64
const AREA_MAX = 80
const DESCRIPTION_MAX = 2000
const SLUG_RE = /^[a-z0-9]+(-[a-z0-9]+)*$/

const PROJECT_STATUSES: ProjectStatus[] = ['active', 'on_hold', 'completed', 'archived']

function slugify(input: string): string {
  return input
    .toLowerCase()
    .normalize('NFD')
    // Strip combining diacritical marks (U+0300–U+036F).
    .replace(/[̀-ͯ]/g, '')
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, NAME_MAX)
}

export function ProjectModal({ goals, entity, onClose, onDeleted }: ProjectModalProps) {
  const { t } = useTranslation()
  const isEdit = entity !== undefined
  const dialogRef = useRef<HTMLDialogElement>(null)
  const titleRef = useRef<HTMLInputElement>(null)
  // See GoalModal — capture trigger so we can restore focus on close.
  const triggerRef = useRef<HTMLElement | null>(
    typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null,
  )
  const { addToast } = useToastStore()
  const createProject = useCreateProject()
  const updateProject = useUpdateProject()
  const deleteProject = useDeleteProject()
  const isDeleting = deleteProject.isPending
  const deleteRef = useRefocusOnFailure(deleteProject.isError) // [F1224-646]

  // Initial values derived from entity (Edit) or defaults (Create)
  const initial = useMemo(
    () => ({
      title: entity?.title ?? '',
      name: entity?.name ?? '',
      area: entity?.area ?? '',
      description: entity?.description ?? '',
      goalId: entity?.goal_id ?? '',
      status: (entity?.status ?? 'active') as ProjectStatus,
      priority: (entity?.priority ?? 3) as 1 | 2 | 3 | 4 | 5,
    }),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [], // intentionally empty — initial values are snapshot at mount
  )

  const [title, setTitle] = useState(initial.title)
  const [name, setName] = useState(initial.name)
  const [nameTouched, setNameTouched] = useState(isEdit) // In edit mode, slug is already set
  const [area, setArea] = useState(initial.area)
  const [description, setDescription] = useState(initial.description)
  const [goalId, setGoalId] = useState(initial.goalId)
  const [status, setStatus] = useState<ProjectStatus>(initial.status)
  const [priority, setPriority] = useState<1 | 2 | 3 | 4 | 5>(initial.priority)
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({})
  const [globalError, setGlobalError] = useState('')

  const isDirty = isEdit
    ? title !== initial.title ||
      area !== initial.area ||
      description !== initial.description ||
      (goalId || '') !== (initial.goalId || '') ||
      status !== initial.status ||
      priority !== initial.priority
    : title.length > 0 ||
      name.length > 0 ||
      area.length > 0 ||
      description.length > 0 ||
      goalId.length > 0 ||
      priority !== 3

  const isDirtyRef = useRef(isDirty)
  isDirtyRef.current = isDirty

  const isPending = isEdit ? updateProject.isPending : createProject.isPending
  const saveRef = useRefocusOnFailure(isEdit ? updateProject.isError : createProject.isError)

  const suggestedSlug = useMemo(() => slugify(title), [title])
  const showSuggestion =
    !isEdit && !nameTouched && name === '' && suggestedSlug.length > 0 && suggestedSlug !== name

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
      errs.title = t('projects.modal.errors.titleRequired')
    } else if (trimmedTitle.length > TITLE_MAX) {
      errs.title = t('projects.modal.errors.titleTooLong')
    }
    // In Edit mode, slug (name) is disabled — skip validation
    if (!isEdit) {
      const trimmedName = name.trim()
      if (!trimmedName) {
        errs.name = t('projects.modal.errors.nameRequired')
      } else if (trimmedName.length > NAME_MAX) {
        errs.name = t('projects.modal.errors.nameTooLong')
      } else if (!SLUG_RE.test(trimmedName)) {
        errs.name = t('projects.modal.errors.nameSlugInvalid')
      }
    }
    if (area.trim().length > AREA_MAX) {
      errs.area = t('projects.modal.errors.areaTooLong')
    }
    if (description.trim().length > DESCRIPTION_MAX) {
      errs.description = t('projects.modal.errors.descriptionTooLong')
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
      if (err.message.startsWith('409')) {
        return t('projects.modal.errors.nameExists')
      }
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

    try {
      if (isEdit && entity) {
        await updateProject.mutateAsync({
          id: entity.id,
          title: title.trim(),
          area: area.trim() || null,
          description: description.trim() || null,
          goal_id: goalId || null,
          status,
          priority,
        })
        addToast({ type: 'success', message: t('projects.modal.updatedToast') })
      } else {
        await createProject.mutateAsync({
          name: name.trim(),
          title: title.trim(),
          area: area.trim() || undefined,
          description: description.trim() || undefined,
          goal_id: goalId || null,
          priority,
        })
        addToast({ type: 'success', message: t('projects.modal.createdToast') })
      }
      dialogRef.current?.close()
    } catch (err) {
      setGlobalError(mapServerError(err))
    }
  }

  // [F1224-167] Hard delete: always confirmed, and the dialog stays open when refused.
  async function handleDelete() {
    if (!entity) return
    if (!window.confirm(t('projects.modal.deleteConfirm', { title: entity.title }))) return
    setGlobalError('')
    try {
      await deleteProject.mutateAsync(entity.id)
      addToast({ type: 'success', message: t('projects.modal.deletedToast') })
      dialogRef.current?.close()
      focusHeading('gtd-projects-heading') // [F1224-644]
      onDeleted?.()
    } catch (err) {
      // [F1224-643] 404: it is already gone, so leave as a successful delete would.
      if (err instanceof Error && err.message.startsWith('404')) {
        addToast({ type: 'info', message: t('common.errors.alreadyGone') })
        dialogRef.current?.close()
        focusHeading('gtd-projects-heading')
        onDeleted?.()
        return
      }
      setGlobalError(mapDeleteError(err))
    }
  }

  function mapDeleteError(err: unknown): string {
    if (err instanceof Error) {
      if (err.message.startsWith('409')) return t('projects.modal.errors.hasTasks')
      if (err.message.startsWith('429')) return t('common.errors.rateLimited')
    }
    return t('common.errors.deleteFailed')
  }

  function handleBackdropClick(e: React.MouseEvent<HTMLDialogElement>) {
    if (e.target === dialogRef.current) {
      attemptClose()
    }
  }

  const priorityLevels: (1 | 2 | 3 | 4 | 5)[] = [1, 2, 3, 4, 5]
  const modalTitleId = isEdit ? 'project-edit-modal-title' : 'project-create-modal-title'
  const idPrefix = isEdit ? 'project-edit' : 'project-create'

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
            {isEdit ? t('projects.modal.titleEdit') : t('projects.modal.titleCreate')}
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
            label={t('projects.modal.titleLabel')}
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
              placeholder={t('projects.modal.titlePlaceholder')}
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
            id={`${idPrefix}-name`}
            label={t('projects.modal.nameLabel')}
            required={!isEdit}
            hint={!isEdit ? t('projects.modal.nameHint') : undefined}
            error={fieldErrors.name}
          >
            <input
              id={`${idPrefix}-name`}
              type="text"
              value={name}
              disabled={isEdit}
              onChange={(e) => {
                setName(e.target.value)
                setNameTouched(true)
                if (fieldErrors.name) {
                  setFieldErrors((prev) => ({ ...prev, name: undefined }))
                }
              }}
              placeholder={t('projects.modal.namePlaceholder')}
              maxLength={NAME_MAX}
              aria-required={!isEdit}
              aria-describedby={
                fieldErrors.name ? `${idPrefix}-name-err` : !isEdit ? `${idPrefix}-name-hint` : undefined
              }
              className="w-full min-h-11 sm:min-h-0 rounded-md px-3 py-2 text-body font-mono"
              style={{
                ...inputBaseStyle,
                opacity: isEdit ? 0.6 : 1,
                cursor: isEdit ? 'not-allowed' : 'text',
              }}
              onFocus={onInputFocus}
              onBlur={onInputBlur}
            />
            {showSuggestion && (
              <button
                type="button"
                onClick={() => {
                  setName(suggestedSlug)
                  setNameTouched(true)
                }}
                className="text-caption mt-1 underline"
                style={{ color: 'var(--color-accent-blue)', background: 'transparent', border: 'none', cursor: 'pointer', padding: 0 }}
              >
                {t('projects.modal.nameSuggestion', { slug: suggestedSlug })}
              </button>
            )}
          </FormField>

          <FormField
            id={`${idPrefix}-area`}
            label={t('projects.modal.areaLabel')}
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
              placeholder={t('projects.modal.areaPlaceholder')}
              maxLength={AREA_MAX}
              aria-describedby={fieldErrors.area ? `${idPrefix}-area-err` : undefined}
              className="w-full min-h-11 sm:min-h-0 rounded-md px-3 py-2 text-body"
              style={inputBaseStyle}
              onFocus={onInputFocus}
              onBlur={onInputBlur}
            />
          </FormField>

          <FormField
            id={`${idPrefix}-description`}
            label={t('projects.modal.descriptionLabel')}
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
              placeholder={t('projects.modal.descriptionPlaceholder')}
              rows={2}
              maxLength={DESCRIPTION_MAX}
              aria-describedby={
                fieldErrors.description ? `${idPrefix}-description-err` : undefined
              }
              className="w-full rounded-md px-3 py-2 text-body resize-none"
              style={inputBaseStyle}
              onFocus={onInputFocus}
              onBlur={onInputBlur}
            />
          </FormField>

          {goals.length > 0 && (
            <FormField id={`${idPrefix}-goal`} label={t('projects.modal.goalLabel')}>
              <select
                id={`${idPrefix}-goal`}
                value={goalId}
                onChange={(e) => setGoalId(e.target.value)}
                className="w-full min-h-11 sm:min-h-0 rounded-md px-3 py-2 text-body"
                style={{
                  background: 'var(--color-bg-input)',
                  border: '1px solid var(--color-border)',
                  color: 'var(--color-text-primary)',
                }}
              >
                <option value="">{t('projects.modal.goalPlaceholderNone')}</option>
                {goals.map((g) => (
                  <option key={g.id} value={g.id}>{g.title}</option>
                ))}
              </select>
            </FormField>
          )}

          <FormField id={`${idPrefix}-status`} label={t('projects.modal.statusLabel')}>
            <select
              id={`${idPrefix}-status`}
              value={status}
              onChange={(e) => setStatus(e.target.value as ProjectStatus)}
              className="w-full min-h-11 sm:min-h-0 rounded-md px-3 py-2 text-body"
              style={{
                background: 'var(--color-bg-input)',
                border: '1px solid var(--color-border)',
                color: 'var(--color-text-primary)',
              }}
            >
              {PROJECT_STATUSES.map((s) => (
                <option key={s} value={s}>
                  {t(`status.${s}`)}
                </option>
              ))}
            </select>
          </FormField>

          <div>
            <span
              id={`${idPrefix}-priority-label`}
              className="text-label block mb-1"
              style={{ color: 'var(--color-text-muted)' }}
            >
              {t('projects.modal.priorityLabel')}
            </span>
            <div
              className="flex gap-2"
              role="radiogroup"
              aria-labelledby={`${idPrefix}-priority-label`}
            >
              {priorityLevels.map((lvl) => (
                <button
                  key={lvl}
                  type="button"
                  role="radio"
                  aria-checked={priority === lvl}
                  onClick={() => setPriority(lvl)}
                  className="flex-1 py-1.5 rounded-md text-caption font-mono transition-colors"
                  style={{
                    border: `1px solid ${priority === lvl ? 'var(--color-accent-blue)' : 'var(--color-border)'}`,
                    background: priority === lvl ? 'var(--color-accent-blue)' : 'var(--color-bg-input)',
                    color: priority === lvl ? 'var(--color-bg-base)' : 'var(--color-text-muted)',
                  }}
                >
                  {lvl}
                </button>
              ))}
            </div>
          </div>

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
                  ? t('projects.modal.submitEdit')
                  : t('projects.modal.submitCreate')}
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
                {t('projects.modal.delete')}
              </button>
            </div>
          )}
        </form>
      </div>
    </dialog>
  )
}
