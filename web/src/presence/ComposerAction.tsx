import { useRef } from 'react'
import type { MouseEvent } from 'react'
import { useTranslation } from 'react-i18next'

// [F1224-506] Windows counts two clicks within 500 ms as a double click by default.
const REPEAT_CLICK_MS = 600

interface ComposerActionProps {
  canSend: boolean
  onSend: () => void
  canStop: boolean
  /** byKeyboard: pressed by keyboard or a screen reader, not by pointer. */
  onStop: (byKeyboard: boolean) => void
}

/** The button at the end of the message box. */
export function ComposerAction({ canSend, onSend, canStop, onStop }: ComposerActionProps) {
  const { t } = useTranslation()
  /** The last click that did something: which job, and when. */
  const lastClick = useRef<{ stop: boolean; at: number } | null>(null)

  // [F1224-506] The second half of a double click lands after the button changed jobs.
  // Ignore it: it was aimed at the job that is gone.
  const onClick = (e: MouseEvent<HTMLButtonElement>) => {
    const last = lastClick.current
    if (last !== null && last.stop !== canStop && Date.now() - last.at < REPEAT_CLICK_MS) return
    lastClick.current = { stop: canStop, at: Date.now() }
    if (canStop) onStop(e.detail === 0)
    else onSend()
  }

  // [F1224-504] one element for both jobs, one width so the message box stays put
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={!canStop && !canSend}
      className="w-20 shrink-0 rounded-md px-2 py-2 text-sm min-h-11 disabled:opacity-50"
      style={
        canStop
          ? { background: 'transparent', border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }
          : { background: 'var(--color-accent-blue)', border: '1px solid transparent', color: 'var(--color-bg-base)' }
      }
    >
      {canStop ? t('presence.stop') : t('presence.send')}
    </button>
  )
}
