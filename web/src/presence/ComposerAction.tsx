import { useTranslation } from 'react-i18next'

interface ComposerActionProps {
  canSend: boolean
  onSend: () => void
  canStop: boolean
  onStop: () => void
}

/** The button at the end of the message box. */
export function ComposerAction({ canSend, onSend, canStop, onStop }: ComposerActionProps) {
  const { t } = useTranslation()
  // [F1224-504] one element for both jobs, one width so the message box stays put
  return (
    <button
      type="button"
      onClick={() => (canStop ? onStop() : onSend())}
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
