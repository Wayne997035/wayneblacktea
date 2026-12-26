import { useTranslation } from 'react-i18next'
import type { ChannelStatus } from './useControlChannel'

interface ConnectionLineProps {
  status: ChannelStatus
  /** byKeyboard: not pressed with a pointer */
  onReconnect: (byKeyboard: boolean) => void
}

const alertClass = 'rounded-md px-4 py-3 text-sm'
const alertStyle = { background: 'var(--color-error-bg)', color: 'var(--color-error)', border: '1px solid var(--color-error)' }

// [F1224-746] What the line is doing, next to the message box. Nothing while it is fine.
export function ConnectionLine({ status, onReconnect }: ConnectionLineProps) {
  const { t } = useTranslation()
  if (status === 'lost') {
    return (
      <div role="alert" className={`${alertClass} flex flex-wrap items-center gap-3`} style={alertStyle}>
        <p className="flex-1 basis-48 min-w-0">{t('presence.lost')}</p>
        <button
          type="button"
          onClick={(e) => onReconnect(e.detail === 0)}
          className="rounded-md px-3 min-h-11 min-w-11"
          style={{ border: '1px solid var(--color-error)' }}
        >
          {t('presence.reconnect')}
        </button>
      </div>
    )
  }
  if (status === 'degraded') {
    return (
      <div role="alert" className={alertClass} style={alertStyle}>
        {t('presence.degraded')}
      </div>
    )
  }
  // [F1224-416]
  if (status === 'reconnecting') {
    return (
      <p role="status" className="text-sm" style={{ color: 'var(--color-text-muted)' }}>
        {t('presence.reconnecting')}
      </p>
    )
  }
  return null
}
