import { Mic } from 'lucide-react'
import { useTranslation } from 'react-i18next'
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
