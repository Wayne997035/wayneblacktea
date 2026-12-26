import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import i18next from 'i18next'
import { render, screen } from '@testing-library/react'

import { LLMHealthBanner } from './LLMHealthBanner'
import type { LLMHealth } from '../../types/api'
import en from '../../i18n/en.json'
import zhTW from '../../i18n/zh-TW.json'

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

  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  it('shows failing provider and model when degraded', () => {
    // [F1203-59]
    ret({ status: 'degraded', providers: [groqDown] })
    render(<LLMHealthBanner />)
    const el = screen.getByRole('alert')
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
      expect(screen.queryByRole('alert')).toBeNull()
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
      expect(screen.queryByRole('alert')).toBeNull()
      unmount()
    }
  })

  it('tolerates null providers', () => {
    // [F1203-59]
    ret({ status: 'degraded', providers: null })
    expect(() => render(<LLMHealthBanner />)).not.toThrow()
    expect(screen.getByRole('alert').textContent).toContain('LLM unavailable')
  })

  const noneSustained = [
    { provider: 'groq', model: 'm1', sustained: false },
    { provider: 'openrouter', model: 'm2', sustained: false },
  ]

  it('F1207-41 renders zh-TW copy', async () => {
    await i18next.changeLanguage('zh-TW')
    ret({ status: 'degraded', providers: [groqDown] })
    render(<LLMHealthBanner />)
    const text = screen.getByRole('alert').textContent ?? ''
    expect(text).toContain('LLM 無法使用')
    expect(text).toContain('groq（no-such-model）失敗：http_404')
    expect(text).not.toContain('LLM unavailable')
    expect(text).not.toContain('failing:')
  })

  it('F1207-41 impaired zh-TW copy', async () => {
    await i18next.changeLanguage('zh-TW')
    ret({ status: 'impaired', providers: [{ provider: 'groq', model: 'm1', sustained: true }] })
    render(<LLMHealthBanner />)
    const text = screen.getByRole('status').textContent ?? ''
    expect(text).toContain('LLM 服務降級 — groq（m1）')
    expect(text).toContain('（使用備援中）')
  })

  it('F1207-41 zh-TW empty list copy', async () => {
    await i18next.changeLanguage('zh-TW')
    ret({ status: 'degraded', providers: [] })
    const first = render(<LLMHealthBanner />)
    expect(screen.getByRole('alert').textContent).toBe('LLM 無法使用')
    first.unmount()
    ret({ status: 'impaired', providers: noneSustained })
    render(<LLMHealthBanner />)
    expect(screen.getByRole('status').textContent).toBe('LLM 服務降級（使用備援中）')
  })

  it('F1207-41 en and zh-TW llmHealth keys match', () => {
    const enKeys = Object.keys(en.llmHealth).sort()
    expect(enKeys).toEqual(Object.keys(zhTW.llmHealth).sort())
    expect(enKeys).toEqual(
      ['degraded', 'degradedWith', 'provider', 'providerFailing', 'separator', 'unavailable', 'unavailableWith'].sort(),
    )
  })

  it('F1207-42 degraded uses role alert', () => {
    ret({ status: 'degraded', providers: [groqDown] })
    render(<LLMHealthBanner />)
    expect(screen.getByRole('alert')).toBeTruthy()
    expect(screen.queryByRole('status')).toBeNull()
  })

  it('F1207-42 impaired uses polite status', () => {
    ret({ status: 'impaired', providers: [{ provider: 'groq', model: 'm1', sustained: true }] })
    render(<LLMHealthBanner />)
    expect(screen.getByRole('status').getAttribute('aria-live')).toBe('polite')
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('F1207-43 degraded with null providers has no dangling dash', () => {
    ret({ status: 'degraded', providers: null })
    render(<LLMHealthBanner />)
    expect(screen.getByRole('alert').textContent).toBe('LLM unavailable')
  })

  it('F1207-43 degraded with empty providers', () => {
    ret({ status: 'degraded', providers: [] })
    render(<LLMHealthBanner />)
    expect(screen.getByRole('alert').textContent).toBe('LLM unavailable')
  })

  it('F1207-43 impaired with no sustained provider', () => {
    ret({ status: 'impaired', providers: noneSustained })
    render(<LLMHealthBanner />)
    expect(screen.getByRole('status').textContent).toBe('LLM degraded (fallback in use)')
  })

  it('F1207-43 multiple failing providers joined', () => {
    ret({
      status: 'degraded',
      providers: [groqDown, { provider: 'openrouter', model: 'm2', sustained: true, last_reason: 'http_500' }],
    })
    render(<LLMHealthBanner />)
    const text = screen.getByRole('alert').textContent ?? ''
    expect(text).toContain('; ')
    expect(text).toContain('groq(no-such-model)')
    expect(text).toContain('openrouter(m2)')
  })

  // [F1224-706]
  it('joins providers with full-width punctuation in zh-TW', async () => {
    await i18next.changeLanguage('zh-TW')
    const down = (provider: string) => ({ provider, model: 'm1', sustained: true })
    ret({ status: 'degraded', providers: [down('groq'), down('openrouter')] })
    render(<LLMHealthBanner />)
    expect(screen.getByRole('alert').textContent).toBe('LLM 無法使用 — groq（m1）；openrouter（m1）')
  })

  it('F1207-44 impaired uses on-hold tokens', () => {
    ret({ status: 'impaired', providers: [{ provider: 'groq', model: 'm1', sustained: true }] })
    const first = render(<LLMHealthBanner />)
    const el = screen.getByRole('status')
    expect(el.style.background).toBe('var(--color-status-on-hold-bg)')
    expect(el.style.color).toBe('var(--color-status-on-hold-text)')
    first.unmount()
    ret({ status: 'degraded', providers: [groqDown] })
    render(<LLMHealthBanner />)
    expect(screen.getByRole('alert').style.background).toBe('var(--color-error-bg)')
  })
})
