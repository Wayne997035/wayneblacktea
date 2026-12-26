import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { RunCard } from './RunCard'
import type { RunSummary } from '../../types/api'

// The example from the HTTP contract.
const EXAMPLE: RunSummary = {
  id: '7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11',
  trigger_type: 'user_intent',
  status: 'completed',
  finish_reason: 'approval_required',
  started_at: '2026-12-26T01:02:03.456Z',
  step_count: 1,
  models: ['claude-haiku-5-5'],
  cost_micro_usd: 873,
  cost_complete: true,
  actions: [{ capability: 'create_task', status: 'pending', approval: 'awaiting' }],
  steps: [
    { type: 'trigger', duration_ms: 0 },
    { type: 'context_compile', duration_ms: 41, status: 'ok' },
    { type: 'model_call', duration_ms: 1204, turn: 1, status: 'ok', model: 'claude-haiku-5-5', finish_reason: 'tool_use' },
    { type: 'capability', duration_ms: 18, turn: 1, status: 'pending', capability: 'create_task' },
    { type: 'result', duration_ms: 0, status: 'completed', finish_reason: 'approval_required' },
  ],
}

const run = (over: Partial<RunSummary> = {}): RunSummary => ({ ...EXAMPLE, ...over })

function show(over: Partial<RunSummary> = {}) {
  cleanup()
  return render(
    <MemoryRouter>
      <RunCard run={run(over)} />
    </MemoryRouter>,
  )
}

const card = () => screen.getByRole('article')
const has = (text: string) => screen.queryByText(text, { exact: true }) !== null

afterEach(async () => {
  await i18next.changeLanguage('en')
})

describe('RunCard', () => {
  // [F1224-571]
  it('words a run in both languages', async () => {
    const cases = [
      { lng: 'zh-TW', trigger: '對話', status: '完成', line: 'claude-haiku-5-5 · 1 步 · $0.0009', two: 'a-model, b-model · 3 步 · $0.0009', none: '沒有問到模型 · 0 步 · $0.0009', failed: '失敗', cancelled: '已停止' },
      { lng: 'en', trigger: 'Chat', status: 'Completed', line: 'claude-haiku-5-5 · 1 step · $0.0009', two: 'a-model, b-model · 3 steps · $0.0009', none: 'No model was asked · 0 steps · $0.0009', failed: 'Failed', cancelled: 'Stopped' },
    ]
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      show()
      const time = card().querySelector('time')!
      expect(time.getAttribute('dateTime')).toBe(EXAMPLE.started_at)
      expect(time.textContent).toBe(
        new Intl.DateTimeFormat(c.lng, { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(EXAMPLE.started_at)),
      )
      expect(screen.getByRole('heading', { level: 3 }).textContent).toBe(`${time.textContent} · ${c.trigger}`)
      expect(card()).toHaveAccessibleName(`${time.textContent} · ${c.trigger}`)
      expect(has(c.status)).toBe(true)
      expect(has(c.line)).toBe(true)

      show({ models: ['a-model', 'b-model'], step_count: 3 })
      expect(has(c.two)).toBe(true)
      show({ models: [], step_count: 0 })
      expect(has(c.none)).toBe(true)
      show({ status: 'failed' })
      expect(has(c.failed)).toBe(true)
      show({ status: 'cancelled' })
      expect(has(c.cancelled)).toBe(true)

      show({ trigger_type: 'cron', status: 'paused' })
      expect(screen.getByRole('heading', { level: 3 }).textContent).toMatch(/ · cron$/)
      expect(has('paused')).toBe(true)

      show({ started_at: 'nope' })
      expect(card().querySelector('time')!.textContent).toBe('—')
    }
  })

  // [F1224-572]
  it('words the cost', async () => {
    const complete: [number, string][] = [
      [0, '$0'], [99, '< $0.0001'], [100, '$0.0001'], [873, '$0.0009'],
      [15000, '$0.0150'], [1000000, '$1.00'], [1500000, '$1.50'],
    ]
    const incomplete = [
      { lng: 'zh-TW', steps: '1 步', unknown: '費用不明', atLeast: '至少 $0.0009' },
      { lng: 'en', steps: '1 step', unknown: 'Cost unknown', atLeast: 'At least $0.0009' },
    ]
    for (const c of incomplete) {
      await i18next.changeLanguage(c.lng)
      for (const [micro, amount] of complete) {
        show({ cost_micro_usd: micro })
        expect(has(`claude-haiku-5-5 · ${c.steps} · ${amount}`), `complete ${micro}`).toBe(true)
      }
      for (const [micro, words] of [[0, c.unknown], [99, c.unknown], [873, c.atLeast]] as const) {
        show({ cost_micro_usd: micro, cost_complete: false })
        expect(has(`claude-haiku-5-5 · ${c.steps} · ${words}`), `incomplete ${micro}`).toBe(true)
      }
    }
  })
})
