import { Mic } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { MicIndicator } from './MicIndicator'
import type { VoiceChat } from './useVoiceChat'

interface VoiceButtonProps {
  voice: VoiceChat
  channelOpen: boolean
}

// [F1224-510] One element for start and stop, so the focus stays on it. The icon
// is always Mic: a crossed-out one while listening would read as "not listening".
export function VoiceButton({ voice, channelOpen }: VoiceButtonProps) {
  const { t } = useTranslation()
  const { available, listening, toggle } = voice
  if (!available) return null
  return (
    <button
      type="button"
      onClick={toggle}
      disabled={!channelOpen && !listening}
      aria-label={t(listening ? 'voice.stop' : 'voice.start')}
      className="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-md disabled:opacity-50"
      style={{
        background: listening ? 'var(--color-error-bg)' : 'transparent',
        border: `1px solid ${listening ? 'var(--color-error)' : 'var(--color-border)'}`,
        color: listening ? 'var(--color-error)' : 'var(--color-text-primary)',
      }}
    >
      <Mic aria-hidden="true" size={20} />
    </button>
  )
}

// [F1224-511] Fixed, not sticky: the whole document scrolls, so a sticky bar
// would leave the screen. No left/right: it keeps the column's left edge.
export function VoiceBar({ voice }: { voice: VoiceChat }) {
  const { t } = useTranslation()
  const { listening, hearing, track, error, notice } = voice
  const errorLine = error !== null && (
    <p role="alert" className="text-sm" style={{ color: 'var(--color-error)' }}>
      {t(`voice.${error}`)}
    </p>
  )
  // [F1224-519] not listening: only the reason, in place under the composer
  if (!listening) return errorLine || null
  return (
    <div
      className="flex flex-wrap items-center gap-3 rounded-md px-3 py-2 empty:hidden"
      style={{
        position: 'fixed',
        bottom: 12,
        zIndex: 10,
        background: 'var(--color-bg-card)',
        border: '1px solid var(--color-border)',
      }}
    >
      <MicIndicator track={track} />
      {/* [F1224-519] no role: read out by a screen reader, the microphone would hear it */}
      {hearing && (
        <p className="text-sm" style={{ color: 'var(--color-text-muted)' }}>
          {t('voice.hearing')}
        </p>
      )}
      {errorLine}
      {/* [F1224-516] */}
      {notice !== null && (
        <p role="status" className="text-sm" style={{ color: 'var(--color-text-muted)' }}>
          {t(`voice.${notice}`)}
        </p>
      )}
    </div>
  )
}
