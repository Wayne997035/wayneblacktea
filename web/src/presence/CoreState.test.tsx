import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { CoreState, presenceStateToVisual } from './CoreState'
import en from '../i18n/en.json'

// [F1209-35]
const expectedTable: Record<string, string> = {
  READY: 'READY',
  REASONING: 'REASONING',
  ACTING: 'ACTING',
  VERIFYING: 'VERIFYING',
  SPEAKING: 'SPEAKING',
  LISTENING: 'LISTENING',
  WAITING_APPROVAL: 'WAITING_APPROVAL',
  RETRIEVING: 'RETRIEVING',
  DEGRADED: 'DEGRADED',
  ERROR: 'ERROR',
  PREPARING: 'CONNECTING',
  RECONNECTING: 'CONNECTING',
  DISCONNECTED: 'OFFLINE',
  ENDED: 'OFFLINE',
}

describe('CoreState', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('maps each known presence state to its visual', () => {
    expect(Object.keys(presenceStateToVisual).sort()).toEqual(Object.keys(expectedTable).sort())
    for (const [state, visual] of Object.entries(expectedTable)) {
      const { unmount } = render(<CoreState state={state} />)
      const el = screen.getByRole('status')
      expect(el).toHaveAttribute('data-visual', visual)
      const label = (en.presence.core as Record<string, string>)[visual]
      expect(el).toHaveTextContent(label)
      unmount()
    }
  })

  it('renders UNKNOWN for states outside the table, never READY', () => {
    for (const state of ['OBSERVING', 'INTERRUPTED', '', 'banana']) {
      const { unmount } = render(<CoreState state={state} />)
      const el = screen.getByRole('status')
      expect(el).toHaveAttribute('data-visual', 'UNKNOWN')
      expect(el).toHaveTextContent(en.presence.core.UNKNOWN)
      unmount()
    }
  })

  it('applies no animation class under prefers-reduced-motion', () => {
    const { container, unmount } = render(<CoreState state="REASONING" />)
    expect(container.querySelector('.animate-pulse')).not.toBeNull()
    unmount()

    vi.stubGlobal('matchMedia', (q: string) => ({
      matches: q.includes('prefers-reduced-motion'),
      media: q,
      addEventListener: () => {},
      removeEventListener: () => {},
    }))
    const r = render(<CoreState state="REASONING" />)
    expect(r.container.querySelector('[class*="animate-"]')).toBeNull()
    expect(screen.getByRole('status')).toHaveAttribute('data-visual', 'REASONING')
  })
})
