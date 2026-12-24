import { useCallback, useEffect, useId, useRef, useState, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'
import { notifyManager, useQueryClient } from '@tanstack/react-query'
import { ChevronRight } from 'lucide-react'
import { PersonaSettings } from './PersonaSettings'
import { PERSONA_KEY } from '../../hooks/usePersona'

const reveal = (element: HTMLElement | null) => element?.scrollIntoView({ block: 'nearest' })

// [F1224-494] The assistant style settings behind a row that starts closed.
// Nothing is remembered across visits and nothing is read while closed.
// [F1224-496] Takes no props and touches nothing of the conversation around it.
export function PersonaPanel() {
  const { t } = useTranslation()
  const contentId = useId()
  const queryClient = useQueryClient()
  const contentRef = useRef<HTMLDivElement>(null)
  const [open, setOpen] = useState(false)
  // The form mounts on the first opening and stays, so closing loses nothing.
  const [opened, setOpened] = useState(false)
  const [unsaved, setUnsaved] = useState(false)
  /** An opening that began without the form and still owes a scroll. */
  const awaitingForm = useRef(false)

  // Watches the cache only; this never starts a read. The form is on screen
  // exactly when a value is held and the last read did not fail.
  const subscribe = useCallback(
    (onChange: () => void) => queryClient.getQueryCache().subscribe(notifyManager.batchCalls(onChange)),
    [queryClient],
  )
  const formShown = useSyncExternalStore(subscribe, () => {
    const state = queryClient.getQueryState(PERSONA_KEY)
    return state?.data !== undefined && state.status !== 'error'
  })

  // Effects run after the commit that removed `hidden`.
  useEffect(() => {
    if (open) reveal(contentRef.current)
  }, [open])

  useEffect(() => {
    if (!open || !formShown || !awaitingForm.current) return
    awaitingForm.current = false
    reveal(contentRef.current)
  }, [open, formShown])

  const toggle = () => {
    if (!open) {
      awaitingForm.current = !formShown
      // [F1224-495] The first opening reads by mounting the form; later ones ask again.
      if (opened) void queryClient.invalidateQueries({ queryKey: PERSONA_KEY })
      setOpened(true)
    }
    setOpen(!open)
  }

  return (
    <div>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={contentId}
        onClick={toggle}
        className="flex w-full min-h-11 items-center justify-between gap-3 rounded-md px-3 text-left text-sm"
        style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
      >
        <span>{t('persona.panelToggle')}</span>
        <ChevronRight
          size={16}
          aria-hidden="true"
          style={{ transition: 'transform 200ms', transform: open ? 'rotate(90deg)' : 'rotate(0deg)' }}
        />
      </button>
      {/* [F1224-495] Outside the hidden container; the live region itself is always present. */}
      <p role="status" className="text-sm" style={{ color: 'var(--color-warning)' }}>
        {unsaved ? t('persona.unsaved') : ''}
      </p>
      <div ref={contentRef} id={contentId} hidden={!open} className="mt-2">
        {opened && <PersonaSettings onUnsavedChange={setUnsaved} />}
      </div>
    </div>
  )
}
