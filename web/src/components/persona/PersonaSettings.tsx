import { useEffect, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { usePersona } from '../../hooks/usePersona'
import { useRefocusWhenDone } from '../../hooks/useRefocusWhenDone'
import { CONTEXT_MODES, VERBOSITY_LEVELS, type ContextMode, type Persona, type Verbosity } from '../../types/api'

const NUMBER_FIELDS = ['directness', 'humor', 'initiative', 'challenge_level'] as const

const textStyle = { color: 'var(--color-text-primary)' }
const mutedStyle = { color: 'var(--color-text-muted)' }
const errorStyle = { color: 'var(--color-error)' }
const selectStyle = {
  background: 'var(--color-bg-input)',
  color: 'var(--color-text-primary)',
  border: '1px solid var(--color-border)',
}

interface PersonaSettingsProps {
  /** [F1224-495] Told whether a changed field differs from the value last read. */
  onUnsavedChange?: (unsaved: boolean) => void
}

export function PersonaSettings({ onUnsavedChange }: PersonaSettingsProps) {
  const { t } = useTranslation()
  const id = useId()
  const { query, mutation, save } = usePersona()
  const locked = mutation.isPending || query.isFetching
  const pressed = useRefocusWhenDone(locked)
  // [F1224-381] Only what the user changed; everything else stays the server's
  // value. Nothing is read back from the controls, which a browser rounds.
  const [edits, setEdits] = useState<Partial<Persona>>({})

  const edit = (change: Partial<Persona>) => {
    mutation.reset()
    setEdits((current) => {
      const next = { ...current, ...change }
      // [F1224-495] A field set back to the value last read is no longer a change.
      for (const field of Object.keys(change) as (keyof Persona)[]) {
        if (next[field] === query.data?.[field]) delete next[field]
      }
      return next
    })
  }

  const read = query.data
  const unsaved =
    read !== undefined && (Object.keys(edits) as (keyof Persona)[]).some((field) => edits[field] !== read[field])
  useEffect(() => {
    onUnsavedChange?.(unsaved)
  }, [unsaved, onUnsavedChange])

  // [F1224-380] A failed read wins over cached values.
  const shown = query.isError || !query.data ? null : { ...query.data, ...edits }

  return (
    <section
      className="rounded-md p-4 mb-6"
      style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
      aria-labelledby={`${id}-title`}
    >
      <h2 id={`${id}-title`} className="text-body-sm mb-2" style={textStyle}>
        {t('persona.title')}
      </h2>
      {/* [F1224-383] */}
      <p className="text-body-sm mb-3" style={mutedStyle}>
        {t('persona.fixedRules')}
      </p>

      {query.isError ? (
        <p role="alert" className="text-body-sm" style={errorStyle}>
          {t('persona.loadFailed')}
        </p>
      ) : !shown ? (
        <p role="status" className="text-body-sm" style={mutedStyle}>
          {t('common.loading')}
        </p>
      ) : (
        // Locked while a save or a re-read is running, so neither overwrites an edit.
        <fieldset disabled={locked} className="min-w-0 flex flex-col gap-3">
          {NUMBER_FIELDS.map((field) => (
            <div key={field} className="flex flex-wrap items-center justify-between gap-x-3">
              <label htmlFor={`${id}-${field}`} className="text-body-sm" style={textStyle}>
                {t(`persona.${field}`)}
              </label>
              <span className="text-body-sm" style={mutedStyle}>
                {shown[field]}
              </span>
              <input
                id={`${id}-${field}`}
                type="range"
                min={0}
                max={1}
                step={0.05}
                value={shown[field]}
                onChange={(e) => edit({ [field]: Number(e.target.value) })}
                className="w-full min-h-11"
                style={{ accentColor: 'var(--color-accent-blue)' }}
              />
            </div>
          ))}

          <div className="flex flex-col gap-1">
            <label htmlFor={`${id}-verbosity`} className="text-body-sm" style={textStyle}>
              {t('persona.verbosityLabel')}
            </label>
            <select
              id={`${id}-verbosity`}
              value={shown.verbosity}
              onChange={(e) => edit({ verbosity: e.target.value as Verbosity })}
              className="w-full min-h-11 px-3 rounded-md text-body-sm"
              style={selectStyle}
            >
              {VERBOSITY_LEVELS.map((level) => (
                <option key={level} value={level}>
                  {t(`persona.verbosity.${level}`)}
                </option>
              ))}
            </select>
          </div>

          <div className="flex flex-col gap-1">
            <label htmlFor={`${id}-mode`} className="text-body-sm" style={textStyle}>
              {t('persona.contextModeLabel')}
            </label>
            <select
              id={`${id}-mode`}
              value={shown.context_mode}
              onChange={(e) => edit({ context_mode: e.target.value as ContextMode })}
              className="w-full min-h-11 px-3 rounded-md text-body-sm"
              style={selectStyle}
            >
              {CONTEXT_MODES.map((mode) => (
                <option key={mode} value={mode}>
                  {t(`persona.contextMode.${mode}`)}
                </option>
              ))}
            </select>
            {shown.context_mode === 'incident' && (
              <p className="text-body-sm" style={mutedStyle}>
                {t('persona.incidentNote')}
              </p>
            )}
          </div>

          <div className="flex flex-wrap items-center gap-3">
            <button
              type="button"
              className="rounded-md px-4 min-h-11 text-body-sm disabled:opacity-50"
              style={{ border: '1px solid var(--color-border)', ...textStyle }}
              onClick={(e) => {
                pressed(e.currentTarget)
                save(shown, () => setEdits({}))
              }}
            >
              {t('persona.save')}
            </button>
            {(mutation.isPending || mutation.isSuccess) && (
              <span role="status" className="text-body-sm" style={mutedStyle}>
                {mutation.isPending ? t('persona.saving') : t('persona.saved')}
              </span>
            )}
            {mutation.isError && (
              <span role="alert" className="text-body-sm" style={errorStyle}>
                {t('persona.saveFailed')}
              </span>
            )}
          </div>
        </fieldset>
      )}
    </section>
  )
}
