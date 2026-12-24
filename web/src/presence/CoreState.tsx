import { useTranslation } from 'react-i18next'

// [F1209-35] Central Core visual for the presence state. TASTE-DEFERRED: look and
// motion curve follow existing theme variables only.

export type VisualState =
  | 'READY'
  | 'LISTENING'
  | 'OBSERVING'
  | 'RETRIEVING'
  | 'REASONING'
  | 'ACTING'
  | 'VERIFYING'
  | 'WAITING_APPROVAL'
  | 'SPEAKING'
  | 'DEGRADED'
  | 'ERROR'
  | 'CONNECTING'
  | 'OFFLINE'

type RenderedVisual = VisualState | 'UNKNOWN'

// The single presence-state -> visual table. OBSERVING is a VisualState member
// owned by a later slice and deliberately NOT a key here; anything outside the
// table renders UNKNOWN, never READY. [F1224-518] LISTENING is set by the chat
// page while the microphone is open, not sent by the server.
// eslint-disable-next-line react-refresh/only-export-components -- dispatch F1209-35 requires the single table to be exported from CoreState.tsx; it is a constant, not a component, so HMR impact is dev-only.
export const presenceStateToVisual: Record<string, VisualState> = {
  READY: 'READY',
  LISTENING: 'LISTENING',
  REASONING: 'REASONING',
  ACTING: 'ACTING',
  VERIFYING: 'VERIFYING',
  SPEAKING: 'SPEAKING',
  WAITING_APPROVAL: 'WAITING_APPROVAL',
  RETRIEVING: 'RETRIEVING',
  DEGRADED: 'DEGRADED',
  ERROR: 'ERROR',
  PREPARING: 'CONNECTING',
  RECONNECTING: 'CONNECTING',
  DISCONNECTED: 'OFFLINE',
  ENDED: 'OFFLINE',
}

const visualColor: Record<RenderedVisual, string> = {
  READY: 'var(--color-accent-blue)',
  LISTENING: 'var(--color-accent-blue)',
  OBSERVING: 'var(--color-accent-blue)',
  RETRIEVING: 'var(--color-info)',
  REASONING: 'var(--color-accent-purple)',
  ACTING: 'var(--color-accent-blue)',
  VERIFYING: 'var(--color-success)',
  WAITING_APPROVAL: 'var(--color-warning)',
  SPEAKING: 'var(--color-accent-blue)',
  DEGRADED: 'var(--color-warning)',
  ERROR: 'var(--color-error)',
  CONNECTING: 'var(--color-text-muted)',
  OFFLINE: 'var(--color-text-disabled)',
  UNKNOWN: 'var(--color-text-disabled)',
}

const animated: ReadonlySet<RenderedVisual> = new Set<RenderedVisual>([
  'REASONING',
  'ACTING',
  'VERIFYING',
  'RETRIEVING',
  'SPEAKING',
  'CONNECTING',
  'WAITING_APPROVAL',
])

function prefersReducedMotion(): boolean {
  if (typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

interface CoreStateProps {
  state: string
}

export function CoreState({ state }: CoreStateProps) {
  const { t } = useTranslation()
  const visual: RenderedVisual = Object.prototype.hasOwnProperty.call(presenceStateToVisual, state)
    ? presenceStateToVisual[state]
    : 'UNKNOWN'
  const animate = animated.has(visual) && !prefersReducedMotion()
  const color = visualColor[visual]

  return (
    <div
      role="status"
      aria-label={t('presence.core.label')}
      data-visual={visual}
      className="flex items-center gap-2"
    >
      <span
        aria-hidden="true"
        className={`inline-block h-3 w-3 rounded-full${animate ? ' animate-pulse' : ''}`}
        style={{ background: color, boxShadow: `0 0 8px ${color}` }}
      />
      <span className="text-sm" style={{ color: 'var(--color-text-primary)' }}>
        {t(`presence.core.${visual}`)}
      </span>
    </div>
  )
}
