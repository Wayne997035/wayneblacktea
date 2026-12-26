import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, within } from '@testing-library/react'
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

// A fresh panel showing one operator.
async function cardFor(over: Partial<OperatorView> = {}) {
  cleanup()
  client = newClient()
  respond = () => ok(list([op(over)]))
  open()
  return screen.findByRole('article')
}

// The card's first list holds its facts.
const lines = (card: HTMLElement) =>
  within(within(card).getAllByRole('list')[0])
    .getAllByRole('listitem')
    .map((li) => li.textContent)

const timeIn = (lng: string, iso: string) =>
  new Intl.DateTimeFormat(lng, { dateStyle: 'medium', timeStyle: 'short' }).format(new Date(iso))

describe('OperatorPanel', () => {
  // [F1224-611]
  it('words an operator in both languages', async () => {
    const last = EXAMPLE.last_run!
    const retryAt = EXAMPLE.backoff_until!
    const ran = (lng: string) => timeIn(lng, last.finished_at)
    const cases = [
      {
        lng: 'zh-TW',
        title: '操作員',
        hint: '定時替你整理資料的背景工作。它們只會提出提案，要你在提案頁同意才會存下來。',
        today: '今天全部操作員花了 $0.0026，每天的上限是 $0.1000。',
        name: '每週回顧',
        about: '把最近 7 天的活動與決策整理成 0 到 5 則知識提案。',
        status: '開啟',
        failedPrefix: '上次失敗，',
        schedule: '每週六 23:00（台北時間）',
        sunday: '每週日 06:05（台北時間）',
        backoff: `上次失敗，${timeIn('zh-TW', retryAt)} 再試一次`,
        next: `下次：${timeIn('zh-TW', retryAt)}`,
        lastHead: `上次：${ran('zh-TW')} · `,
        failed: '失敗 · 2 則提案 · $0.0013',
        link: '2 則提案',
        reason: '提案沒有存成功（write_failed）',
        streak: '連續失敗 1 次',
        spent: '今天花了 $0.0026',
        never: '還沒跑過',
        none: '沒有提案',
        one: '1 則提案',
        outcomes: {
          succeeded: '完成 · 沒有提案',
          nothing_to_do: '資料不夠，沒有問模型',
          no_new_input: '沒有新資料，沒有問模型',
          failed: '失敗',
          cancelled: '已停止',
          interrupted: '被中斷，伺服器重新啟動了',
        },
        others: [
          ['activity_digest', '活動彙整', '把最近 30 天的活動依來源合併成知識提案。'],
          ['knowledge_digest', '知識整併', '把標籤重疊的知識合併成一則提案。'],
          ['playbook_review', '做法歸納', '從最近 30 天的決策歸納出做事慣例的提案。'],
        ],
      },
      {
        lng: 'en',
        title: 'Operators',
        hint: 'Background jobs that tidy up your data on a schedule. They only make proposals; nothing is saved until you accept it on the proposals page.',
        today: 'All operators spent $0.0026 today. The daily limit is $0.1000.',
        name: 'Weekly review',
        about: 'Turns the last 7 days of activity and decisions into up to 5 knowledge proposals.',
        status: 'On',
        failedPrefix: 'The last run failed.',
        schedule: 'Every Saturday at 23:00 (Taipei time)',
        sunday: 'Every Sunday at 06:05 (Taipei time)',
        backoff: `The last run failed. Trying again at ${timeIn('en', retryAt)}`,
        next: `Next: ${timeIn('en', retryAt)}`,
        lastHead: `Last: ${ran('en')} · `,
        failed: 'failed · 2 proposals · $0.0013',
        link: '2 proposals',
        reason: 'A proposal could not be saved (write_failed)',
        streak: 'Failures in a row: 1',
        spent: 'Spent today: $0.0026',
        never: 'Has not run yet',
        none: 'no proposals',
        one: '1 proposal',
        outcomes: {
          succeeded: 'completed · no proposals',
          nothing_to_do: 'not enough data, the model was not asked',
          no_new_input: 'nothing new, the model was not asked',
          failed: 'failed',
          cancelled: 'stopped',
          interrupted: 'interrupted by a server restart',
        },
        others: [
          ['activity_digest', 'Activity digest', 'Merges the last 30 days of activity into knowledge proposals, one source at a time.'],
          ['knowledge_digest', 'Knowledge digest', 'Merges knowledge items that share tags into one proposal.'],
          ['playbook_review', 'Playbook review', 'Drafts playbook proposals from the last 30 days of decisions.'],
        ],
      },
    ]

    for (const c of cases) {
      await i18next.changeLanguage(c.lng)

      // The contract's example: a failed run whose retry is the next run.
      let card = await cardFor()
      expect(screen.getByRole('heading', { level: 2 }).textContent).toBe(c.title)
      expect(screen.getByRole('region', { name: c.title })).toContainElement(card)
      expect(screen.getByText(c.hint, { exact: true })).toBeInTheDocument()
      expect(screen.getByText(c.today, { exact: true })).toBeInTheDocument()
      expect(card).toHaveAccessibleName(c.name)
      expect(within(card).getByText(c.status, { exact: true })).toBeInTheDocument()
      expect(within(card).getByText(c.about, { exact: true })).toBeInTheDocument()
      expect(lines(card)).toEqual([
        c.schedule,
        c.backoff,
        `${c.lastHead}${c.failed}`,
        c.reason,
        c.streak,
        c.spent,
      ])
      expect(within(card).getByRole('link', { name: c.link })).toHaveAttribute('href', '/proposals')

      card = await cardFor({
        manifest: { ...EXAMPLE.manifest, schedule: { weekday: 0, hour: 6, minute: 5, timezone: 'Asia/Taipei' } },
        failure_streak: 0,
        next_run_at: undefined,
        backoff_until: undefined,
        last_run: undefined,
      })
      expect(lines(card)).toEqual([c.sunday, c.never, c.spent])

      for (const [outcome, words] of Object.entries(c.outcomes)) {
        card = await cardFor({ last_run: { ...last, outcome, proposals: 0 } })
        expect(lines(card), outcome).toContain(`${c.lastHead}${words} · $0.0013`)
        expect(within(card).queryByRole('link'), outcome).toBeNull()
        // Only a failed run has a reason.
        expect(within(card).queryByText(c.reason) !== null, outcome).toBe(outcome === 'failed')
      }
      expect(c.outcomes.succeeded.endsWith(c.none)).toBe(true)

      card = await cardFor({ last_run: { ...last, proposals: 1 } })
      expect(within(card).getByRole('link', { name: c.one })).toBeInTheDocument()

      // [F1224-611] Which "next" line, if any.
      card = await cardFor({ lifecycle: 'paused', status: 'paused', next_run_at: undefined })
      expect(lines(card)).not.toContain(c.backoff)
      expect(lines(card)).not.toContain(c.next)
      card = await cardFor({ backoff_until: undefined })
      expect(lines(card)).toContain(c.next)
      card = await cardFor({ last_run: { ...last, outcome: 'interrupted' } })
      expect(lines(card)).toContain(c.next)
      expect(lines(card)).not.toContain(c.backoff)
      card = await cardFor({
        backoff_until: '2026-12-26T02:15:00.000Z',
        last_run: { ...last, error_code: 'daily_budget_exceeded' },
      })
      expect(lines(card)).toContain(c.next)
      expect(lines(card).join('\n')).not.toContain(c.failedPrefix)

      for (const [key, name, about] of c.others) {
        card = await cardFor({ key })
        expect(card).toHaveAccessibleName(name)
        expect(within(card).getByText(about, { exact: true })).toBeInTheDocument()
      }
    }

    // Words the server sends that have no wording here are shown as they are.
    let card = await cardFor({
      key: 'new_one',
      status: 'odd',
      next_run_at: 'nope',
      backoff_until: undefined,
      last_run: { ...last, finished_at: 'nope', outcome: 'strange', proposals: 0 },
    })
    expect(card).toHaveAccessibleName('new_one')
    expect(within(card).getByText('odd', { exact: true })).toBeInTheDocument()
    expect(within(card).getByText(EXAMPLE.manifest.objective, { exact: true })).toBeInTheDocument()
    expect(lines(card)).toContain('Next: —')
    expect(lines(card)).toContain('Last: — · strange · $0.0013')
    card = await cardFor({ last_run: { ...last, error_code: 'brand_new' } })
    expect(lines(card)).toContain('brand_new')
  })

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
