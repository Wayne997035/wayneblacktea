import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen } from '@testing-library/react'

import { LLMHealthBanner } from './LLMHealthBanner'
import type { LLMHealth } from '../../types/api'

const useLLMHealthMock = vi.fn()
vi.mock('../../hooks/useLLMHealth', () => ({
  useLLMHealth: () => useLLMHealthMock(),
}))

const groqDown = { provider: 'groq', model: 'no-such-model', sustained: true, last_reason: 'http_404' }

function ret(data: LLMHealth | undefined, isError = false) {
  useLLMHealthMock.mockReturnValue({ data, isError })
}

describe('LLMHealthBanner', () => {
  beforeEach(() => {
    useLLMHealthMock.mockReset()
  })

  it('shows failing provider and model when degraded', () => {
    // [F1203-59]
    ret({ status: 'degraded', providers: [groqDown] })
    render(<LLMHealthBanner />)
    const el = screen.getByRole('status')
    expect(el.textContent).toContain('groq(no-such-model)')
    expect(el.textContent).toContain('http_404')
    expect(el.textContent).toContain('LLM unavailable')
  })

  it('shows when impaired', () => {
    // [F1203-59]
    ret({
      status: 'impaired',
      providers: [
        { provider: 'groq', model: 'm1', sustained: true },
        { provider: 'openrouter', model: 'm2', sustained: false },
      ],
    })
    render(<LLMHealthBanner />)
    const text = screen.getByRole('status').textContent ?? ''
    expect(text).toContain('groq(m1)')
    expect(text).not.toContain('openrouter(m2)')
    expect(text).toContain('fallback in use')
  })

  it('hidden for ok, unknown and unconfigured', () => {
    // [F1203-59]
    for (const status of ['ok', 'unknown', 'unconfigured'] as const) {
      ret({ status, providers: [groqDown] })
      const { unmount } = render(<LLMHealthBanner />)
      expect(screen.queryByRole('status')).toBeNull()
      unmount()
    }
  })

  it('hidden and no crash on fetch error', () => {
    // [F1203-59]
    const rows: (LLMHealth | undefined)[] = [undefined, { status: 'degraded', providers: [groqDown] }]
    for (const data of rows) {
      ret(data, true)
      let unmount = () => {}
      expect(() => { unmount = render(<LLMHealthBanner />).unmount }).not.toThrow()
      expect(screen.queryByRole('status')).toBeNull()
      unmount()
    }
  })

  it('tolerates null providers', () => {
    // [F1203-59]
    ret({ status: 'degraded', providers: null })
    expect(() => render(<LLMHealthBanner />)).not.toThrow()
    expect(screen.getByRole('status').textContent).toContain('LLM unavailable')
  })
})
