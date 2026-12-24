import { useTranslation } from 'react-i18next'

interface ComposerActionProps {
  canSend: boolean
  onSend: () => void
}

/** The button at the end of the message box. */
export function ComposerAction({ canSend, onSend }: ComposerActionProps) {
  const { t } = useTranslation()
  return (
    <button
      type="button"
      onClick={onSend}
      disabled={!canSend}
      className="rounded-md px-4 py-2 text-sm min-h-11 disabled:opacity-50"
      style={{ background: 'var(--color-accent-blue)', color: 'var(--color-bg-base)' }}
    >
      {t('presence.send')}
    </button>
  )
}
