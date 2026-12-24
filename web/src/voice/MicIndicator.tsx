import { useCallback, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'

const TRACK_EVENTS = ['ended', 'mute', 'unmute']

interface MicIndicatorProps {
  track: MediaStreamTrack | null
}

/**
 * [F1224-467] The one microphone lamp. It reads the track and nothing else: lit
 * while the track is live and not muted by the system. `stop()` fires no
 * `ended`, so whoever stops a track must also pass null.
 */
export function MicIndicator({ track }: MicIndicatorProps) {
  const { t } = useTranslation()
  const subscribe = useCallback(
    (onChange: () => void) => {
      TRACK_EVENTS.forEach((type) => track?.addEventListener(type, onChange))
      return () => TRACK_EVENTS.forEach((type) => track?.removeEventListener(type, onChange))
    },
    [track],
  )
  // React reads the snapshot again right after subscribing.
  const live = useSyncExternalStore(
    subscribe,
    () => track !== null && track.readyState === 'live' && !track.muted,
  )

  if (!live) return null
  return (
    <span
      role="status"
      className="inline-flex items-center gap-2 text-sm"
      style={{ color: 'var(--color-text-primary)' }}
    >
      <span
        aria-hidden="true"
        className="inline-block h-3 w-3 rounded-full motion-safe:animate-pulse"
        style={{ background: 'var(--color-error)' }}
      />
      {t('voice.listening')}
    </span>
  )
}
