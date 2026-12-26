import { useCallback, useSyncExternalStore } from 'react'
import { useTranslation } from 'react-i18next'

const TRACK_EVENTS = ['ended', 'mute', 'unmute']

interface CameraIndicatorProps {
  track: MediaStreamTrack | null
}

/**
 * [F1224-551] The camera lamp. It reads the track and nothing else: lit while
 * the track is live, also while it is muted, because a camera without a picture
 * is still open. `stop()` fires no `ended`, so whoever stops a track must also
 * pass null.
 */
export function CameraIndicator({ track }: CameraIndicatorProps) {
  const { t } = useTranslation()
  const subscribe = useCallback(
    (onChange: () => void) => {
      TRACK_EVENTS.forEach((type) => track?.addEventListener(type, onChange))
      return () => TRACK_EVENTS.forEach((type) => track?.removeEventListener(type, onChange))
    },
    [track],
  )
  const live = useSyncExternalStore(subscribe, () => track !== null && track.readyState === 'live')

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
      {t('camera.on')}
    </span>
  )
}
