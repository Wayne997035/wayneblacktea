import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { OperatorPanel } from './OperatorPanel'
import { RunCard } from './RunCard'
import type { OperatorsResponse, OperatorView, RunSummary } from '../../types/api'

// The example from the HTTP contract.
const EXAMPLE: OperatorView = {
  key: 'activity_review',
  version: 1,
  manifest: {
    objective: 'Turn the last 7 days of activity and decisions into knowledge proposals',
    schedule: { weekday: 6, hour: 23, minute: 0, timezone: 'Asia/Taipei' },
    capabilities: ['propose_knowledge'],
    budget: { max_input_chars: 40000, max_calls: 5, max_cost_micro_usd: 30000, max_duration_seconds: 300 },
  },
  status: 'active',
  lifecycle: 'active',
  failure_streak: 1,
  next_run_at: '2026-12-26T03:10:04.512Z',
  backoff_until: '2026-12-26T03:10:04.512Z',
  last_run: {
    started_at: '2026-12-26T02:10:00.123Z',
    finished_at: '2026-12-26T02:10:04.512Z',
    outcome: 'failed',
    error_code: 'write_failed',
    proposals: 2,
    cost_micro_usd: 1312,
    run_id: '7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11',
  },
  today_spent_micro_usd: 2625,
  dry_run: {
    finished_at: '2026-12-26T01:30:02.007Z',
    outcome: 'succeeded',
    cost_micro_usd: 1313,
    items: [{ type: 'knowledge', title: '先寫會紅的測試', content: '這週三次修正都是先有失敗的測試才動手。' }],
  },
}

const op = (over: Partial<OperatorView> = {}): OperatorView => ({ ...EXAMPLE, ...over })

const list = (operators: OperatorView[]): OperatorsResponse => ({
  operators,
  daily_spent_micro_usd: 2625,
  daily_limit_micro_usd: 100000,
})

const ok = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

let calls: string[] = []
let respond: (method: string, path: string) => Response | Promise<Response>
let client: QueryClient

// The defaults of main.tsx, apart from `retry`.
const newClient = () =>
  new QueryClient({
    defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 30_000 } },
  })

function open() {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <OperatorPanel />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const gets = () => calls.filter((c) => c === 'GET /api/operators').length
// The second step lets the answer to a request sent by the first one be drawn.
const tick = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
    await vi.advanceTimersByTimeAsync(1)
  })

beforeEach(() => {
  calls = []
  client = newClient()
  respond = () => ok(list([op()]))
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      const path = String(input)
      calls.push(`${method} ${path}`)
      return Promise.resolve(respond(method, path))
    }),
  )
})

afterEach(async () => {
  cleanup()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

describe('OperatorPanel', () => {
  // [F1224-610]
  it('polls while something runs', async () => {
    vi.useFakeTimers()
    const others: unknown[][] = [
      ['runtime', 'runs', ''],
      ['proposals', 'pending'],
      ['proposals', 'all', 'accepted'],
    ]
    const stale = () => others.map((key) => client.getQueryState(key)?.isInvalidated)
    const seed = () => others.forEach((key) => client.setQueryData(key, []))
    const two = (status: string) => () => ok(list([op(), op({ key: 'activity_digest', status })]))

    seed()
    respond = two('running')
    open()
    await tick(0)
    expect(gets()).toBe(1)
    await tick(3000)
    expect(gets()).toBe(2)
    await tick(3000)
    expect(gets()).toBe(3)
    expect(stale()).toEqual([false, false, false])

    respond = two('active')
    await tick(3000)
    expect(gets()).toBe(4)
    expect(stale()).toEqual([true, true, true])
    await tick(10_000)
    expect(gets()).toBe(4)

    // The first answer is not a change, and nothing running means no polling.
    cleanup()
    client = newClient()
    calls = []
    seed()
    open()
    await tick(0)
    await tick(10_000)
    expect(gets()).toBe(1)
    expect(stale()).toEqual([false, false, false])
  })

  // [F1224-617]
  it("run history knows the operators' words", async () => {
    const operatorRun = (error_code: string, capability: string): RunSummary => ({
      id: 'r1',
      trigger_type: 'operator',
      status: 'failed',
      error_code,
      started_at: '2026-12-26T02:10:00.123Z',
      step_count: 1,
      models: ['claude-haiku-5-5'],
      cost_micro_usd: 1312,
      cost_complete: true,
      actions: [{ capability, status: 'executed' }],
      steps: [],
    })
    const show = (run: RunSummary) => {
      cleanup()
      render(
        <MemoryRouter>
          <RunCard run={run} />
        </MemoryRouter>,
      )
    }
    const has = (text: string) => screen.queryByText(text, { exact: true }) !== null
    const cases = [
      {
        lng: 'zh-TW',
        trigger: '操作員',
        knowledge: '提出知識提案：已執行',
        playbook: '提出做事慣例提案：已執行',
        budget: '操作員今天的花費到上限了（daily_budget_exceeded）',
        reasons: {
          unusable_reply: '模型的回答格式不對（unusable_reply）',
          read_failed: '讀不到要整理的資料（read_failed）',
          write_failed: '提案沒有存成功（write_failed）',
          state_unavailable: '讀寫操作員的狀態失敗（state_unavailable）',
          internal_error: '程式發生錯誤（internal_error）',
        },
      },
      {
        lng: 'en',
        trigger: 'Operator',
        knowledge: 'Propose knowledge: done',
        playbook: 'Propose a playbook: done',
        budget: "The operators reached today's spending limit (daily_budget_exceeded)",
        reasons: {
          unusable_reply: "The model's answer was not in the expected format (unusable_reply)",
          read_failed: 'The data to work on could not be read (read_failed)',
          write_failed: 'A proposal could not be saved (write_failed)',
          state_unavailable: "The operator's state could not be read or saved (state_unavailable)",
          internal_error: 'The program hit an error (internal_error)',
        },
      },
    ]
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      show(operatorRun('daily_budget_exceeded', 'propose_knowledge'))
      expect(screen.getByRole('heading').textContent?.endsWith(` · ${c.trigger}`)).toBe(true)
      expect(has(c.knowledge)).toBe(true)
      expect(has(c.budget)).toBe(true)
      for (const [code, text] of Object.entries(c.reasons)) {
        show(operatorRun(code, 'propose_playbook'))
        expect(has(text), code).toBe(true)
        expect(has(c.playbook)).toBe(true)
      }
    }
  })
})
