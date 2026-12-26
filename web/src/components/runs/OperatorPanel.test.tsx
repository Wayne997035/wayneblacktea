import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { OperatorPanel } from './OperatorPanel'
import { RunCard } from './RunCard'
import { RunsPage } from '../../pages/RunsPage'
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
let bodies: unknown[] = []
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
const posts = () => calls.filter((c) => c.startsWith('POST '))

// A response the test lets go of later.
function held() {
  let release: (response: Response) => void = () => {}
  const promise = new Promise<Response>((resolve) => {
    release = resolve
  })
  return { promise, release: (response: Response) => act(async () => release(response)) }
}
// The second step lets the answer to a request sent by the first one be drawn.
const tick = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
    await vi.advanceTimersByTimeAsync(1)
  })

beforeEach(() => {
  calls = []
  bodies = []
  client = newClient()
  respond = () => ok(list([op()]))
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      const path = String(input)
      calls.push(`${method} ${path}`)
      if (method === 'POST') bodies.push(init?.body)
      return Promise.resolve(respond(method, path))
    }),
  )
})

afterEach(async () => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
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

  // [F1224-612]
  it('buttons follow state', async () => {
    const shownButtons = (card: HTMLElement) =>
      within(card)
        .getAllByRole('button')
        .map((b) => `${b.textContent}${(b as HTMLButtonElement).disabled ? ' (off)' : ''}`)
    const idle = ['Run once', 'Dry run']
    const off = ['Run once (off)', 'Dry run (off)']
    const states: [string, string, string[]][] = [
      ['active', 'active', ['Pause', ...idle, 'Disable']],
      ['paused', 'paused', ['Resume', ...idle, 'Disable']],
      ['degraded', 'degraded', ['Pause', 'Resume', ...idle, 'Disable']],
      ['disabled', 'disabled', ['Enable', ...off]],
      ['not_configured', 'active', ['Pause', ...off, 'Disable']],
      ['running', 'active', ['Pause', ...off, 'Disable']],
      ['running', 'paused', ['Resume', ...off, 'Disable']],
      ['running', 'disabled', ['Enable', ...off]],
      ['odd', 'odd', ['Disable']],
    ]
    for (const [status, lifecycle, buttons] of states) {
      const card = await cardFor({ status, lifecycle })
      expect(shownButtons(card), `${status}/${lifecycle}`).toEqual([...buttons, 'Settings'])
    }
    await i18next.changeLanguage('zh-TW')
    let card = await cardFor({ status: 'running', lifecycle: 'disabled' })
    expect(within(card).getByText('正在停止', { exact: true })).toBeInTheDocument()
    card = await cardFor({ status: 'degraded', lifecycle: 'degraded' })
    expect(shownButtons(card)).toEqual(['暫停', '繼續', '跑一次', '試跑', '停用', '看設定'])
    expect(within(card).getByRole('button', { name: '跑一次 每週回顧' })).toBeInTheDocument()
    expect(within(card).getByRole('button', { name: '試跑 每週回顧' })).toHaveAccessibleDescription(
      '試跑會花少量費用，不會寫入。',
    )
    await i18next.changeLanguage('en')

    // The five paths, word for word; `Enable` is `resume`.
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const presses: [string, string, string][] = [
      ['active', 'Pause', 'pause'],
      ['paused', 'Resume', 'resume'],
      ['active', 'Run once', 'run'],
      ['active', 'Dry run', 'dry-run'],
      ['active', 'Disable', 'disable'],
      ['disabled', 'Enable', 'resume'],
    ]
    const user = userEvent.setup()
    for (const [state, label, action] of presses) {
      card = await cardFor({ status: state, lifecycle: state })
      respond = (method) =>
        method === 'GET' ? ok(list([op({ status: state, lifecycle: state })])) : ok(op(), 202)
      calls = []
      await user.click(within(card).getByRole('button', { name: `${label} Weekly review` }))
      await waitFor(() => expect(gets()).toBe(1))
      expect(posts()).toEqual([`POST /api/operators/activity_review/${action}`])
    }
    expect(bodies).toEqual(presses.map(() => undefined))

    card = await cardFor({ key: 'a b/c' })
    calls = []
    await user.click(within(card).getByRole('button', { name: 'Run once a b/c' }))
    await waitFor(() => expect(posts()).toEqual(['POST /api/operators/a%20b%2Fc/run']))

    // What the server answered is drawn without waiting for the next read.
    card = await cardFor()
    let reading = false
    respond = (method) => {
      if (method === 'POST') return ok(op({ status: 'running' }), 202)
      reading = true
      return new Promise<Response>(() => {})
    }
    await user.click(within(card).getByRole('button', { name: 'Run once Weekly review' }))
    await waitFor(() => expect(within(card).getByText('Running', { exact: true })).toBeInTheDocument())
    expect(reading).toBe(true)

    // Twice before anything is redrawn is still once.
    card = await cardFor()
    calls = []
    const run = within(card).getByRole('button', { name: 'Run once Weekly review' })
    respond = (method) => (method === 'GET' ? ok(list([op()])) : ok(op(), 202))
    await act(async () => {
      run.click()
      run.click()
    })
    await waitFor(() => expect(gets()).toBe(1))
    expect(posts()).toHaveLength(1)
  })

  // [F1224-612]
  it('holds one card while its control is on the way', async () => {
    const degraded = { status: 'degraded', lifecycle: 'degraded' }
    const two = [op(degraded), op({ ...degraded, key: 'activity_digest' })]
    const answer = held()
    respond = (method) => (method === 'GET' ? ok(list(two)) : answer.promise)
    open()
    const [first, second] = await screen.findAllByRole('article')
    const off = (card: HTMLElement) =>
      within(card)
        .getAllByRole('button')
        .filter((b) => b.textContent !== 'Settings')
        .map((b) => (b as HTMLButtonElement).disabled)
    const user = userEvent.setup()
    await user.click(within(first).getByRole('button', { name: 'Run once Weekly review' }))
    expect(off(first)).toEqual([true, true, true, true, true])
    expect(off(second)).toEqual([false, false, false, false, false])
    await user.click(within(second).getByRole('button', { name: 'Pause Activity digest' }))
    expect(posts()).toEqual([
      'POST /api/operators/activity_review/run',
      'POST /api/operators/activity_digest/pause',
    ])
    await answer.release(ok(op(degraded)))
    await waitFor(() => expect(off(first)).toEqual([false, false, false, false, false]))
  })

  // [F1224-612]
  it('gives the focus back after a control', async () => {
    // jsdom keeps the focus on a button that gets disabled; a browser does not.
    const dropFocus = () => {
      const other = document.createElement('button')
      document.body.append(other)
      other.focus()
      other.remove()
      expect(document.body).toHaveFocus()
    }
    const user = userEvent.setup()
    const press = async (label: string) => {
      const card = await cardFor()
      const answer = held()
      let now = op()
      respond = (method) => (method === 'GET' ? ok(list([now, op({ key: 'activity_digest' })])) : answer.promise)
      await act(async () => void (await client.invalidateQueries({ queryKey: ['operators'] })))
      const button = within(card).getByRole('button', { name: `${label} Weekly review` })
      await user.click(button)
      return {
        card,
        button,
        answer: (response: Response, next: OperatorView = now) => {
          now = next
          return answer.release(response)
        },
      }
    }

    // Success, and the button is gone: the card's title takes the focus.
    const paused = op({ status: 'paused', lifecycle: 'paused' })
    let pressed = await press('Pause')
    dropFocus()
    await pressed.answer(ok(paused), paused)
    await waitFor(() => expect(within(pressed.card).getByRole('heading', { level: 3 })).toHaveFocus())

    // Success, and the button is there but cannot be pressed.
    const running = op({ status: 'running' })
    pressed = await press('Run once')
    dropFocus()
    await pressed.answer(ok(running, 202), running)
    await waitFor(() => expect(within(pressed.card).getByRole('heading', { level: 3 })).toHaveFocus())

    // Failure: back to the button.
    pressed = await press('Run once')
    dropFocus()
    await pressed.answer(ok({ error: 'already_running' }, 409))
    await waitFor(() => expect(pressed.button).toHaveFocus())

    // The read that follows a failure can take the button away again: the title then.
    pressed = await press('Run once')
    dropFocus()
    const read = held()
    respond = () => read.promise
    await pressed.answer(ok({ error: 'already_running' }, 409))
    await waitFor(() => expect(pressed.button).toHaveFocus())
    await read.release(ok(list([running, op({ key: 'activity_digest' })])))
    await waitFor(() => expect(within(pressed.card).getByRole('heading', { level: 3 })).toHaveFocus())

    // The user went elsewhere: left alone.
    pressed = await press('Run once')
    const elsewhere = screen.getByRole('button', { name: 'Run once Activity digest' })
    elsewhere.focus()
    await pressed.answer(ok(op(), 202))
    await waitFor(() => expect(pressed.button).toBeEnabled())
    expect(elsewhere).toHaveFocus()
  })

  // [F1224-612] Every status has its label; a capability with no wording stays as sent.
  it('labels every status', async () => {
    const labels: [string, Record<string, string>][] = [
      [
        'zh-TW',
        {
          active: '開啟',
          running: '執行中',
          paused: '已暫停',
          degraded: '連續失敗，已停止排程',
          disabled: '已停用',
          not_configured: '未設定模型金鑰',
        },
      ],
      [
        'en',
        {
          active: 'On',
          running: 'Running',
          paused: 'Paused',
          degraded: 'Kept failing, schedule stopped',
          disabled: 'Disabled',
          not_configured: 'No model key set',
        },
      ],
    ]
    for (const [lng, words] of labels) {
      await i18next.changeLanguage(lng)
      for (const [status, label] of Object.entries(words)) {
        const card = await cardFor({ status })
        expect(within(card).getByText(label, { exact: true }), status).toBeInTheDocument()
      }
    }
    const card = await cardFor({ manifest: { ...EXAMPLE.manifest, capabilities: ['propose_playbook', 'brand_new'] } })
    expect(within(card).getByText('Propose a playbook, brand_new', { exact: true })).toBeInTheDocument()
    // [F1224-705] A status that is also the name of an Object property is just unknown.
    const badge = async (status: string) =>
      within(await cardFor({ status })).getByText(status, { exact: true }).getAttribute('style')
    const unknown = await badge('brand_new')
    expect(unknown).toContain('--color-status-archived-bg')
    expect(await badge('constructor')).toBe(unknown)
  })

  // [F1224-613]
  it('disable asks first', async () => {
    const cases = [
      {
        lng: 'zh-TW',
        disable: '停用 每週回顧',
        others: ['暫停', '繼續', '跑一次', '試跑'],
        question:
          '要停用「每週回顧」嗎？正在跑的那次會立刻停止，之後不會自動執行，也不能手動跑，直到你按「啟用」。',
      },
      {
        lng: 'en',
        disable: 'Disable Weekly review',
        others: ['Pause', 'Resume', 'Run once', 'Dry run'],
        question:
          'Disable "Weekly review"? A run in progress stops at once. It will not run on schedule or by hand until you press Enable.',
      },
    ]
    const degraded = { status: 'degraded', lifecycle: 'degraded' }
    const user = userEvent.setup()
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
      const card = await cardFor(degraded)
      respond = (method) => (method === 'GET' ? ok(list([op(degraded)])) : ok(op(degraded)))
      calls = []
      await user.click(within(card).getByRole('button', { name: c.disable }))
      expect(confirm.mock.calls).toEqual([[c.question]])
      expect(posts()).toEqual([])

      confirm.mockClear().mockReturnValue(true)
      await user.click(within(card).getByRole('button', { name: c.disable }))
      await waitFor(() => expect(posts()).toEqual(['POST /api/operators/activity_review/disable']))

      confirm.mockClear()
      calls = []
      for (const [i, label] of c.others.entries()) {
        const button = within(card).getByRole('button', { name: new RegExp(`^${label} `) })
        await waitFor(() => expect(button).toBeEnabled())
        await user.click(button)
        await waitFor(() => expect(posts()).toHaveLength(i + 1))
      }
      expect(confirm).not.toHaveBeenCalled()
      confirm.mockRestore()
    }
  })

  // [F1224-614]
  it('says why a control failed', async () => {
    const MARK = 'raw-server-text-7f3a'
    const refuse = (code: string, status: number) => () => ok({ error: code, detail: MARK }, status)
    const failures: [() => Response | Promise<Response>, string][] = [
      [refuse('already_running', 409), 'already_running'],
      [refuse('operator_disabled', 409), 'operator_disabled'],
      [refuse('not_configured', 409), 'not_configured'],
      [refuse('daily_budget_exceeded', 409), 'daily_budget_exceeded'],
      [refuse('operators_unavailable', 500), 'generic'],
      [() => new Response(MARK, { status: 502 }), 'generic'],
      [() => Promise.reject(new TypeError(MARK)), 'generic'],
    ]
    const words: Record<string, Record<string, string>> = {
      'zh-TW': {
        run: '跑一次 每週回顧',
        already_running: '它正在跑，等這次結束再按。',
        operator_disabled: '它已經停用，先按「啟用」。',
        not_configured: '伺服器沒有設定模型金鑰，不能執行。',
        daily_budget_exceeded: '今天的花費到上限了，明天再試。',
        generic: '沒有成功，請再試一次。',
      },
      en: {
        run: 'Run once Weekly review',
        already_running: 'It is already running. Wait for this run to finish.',
        operator_disabled: 'It is disabled. Press Enable first.',
        not_configured: 'The server has no model key, so it cannot run.',
        daily_budget_exceeded: "Today's spending limit is reached. Try again tomorrow.",
        generic: 'That did not work. Please try again.',
      },
    }
    const user = userEvent.setup()
    for (const [lng, text] of Object.entries(words)) {
      await i18next.changeLanguage(lng)
      for (const [failure, sentence] of failures) {
        const card = await cardFor()
        let answer = failure
        respond = (method) => (method === 'GET' ? ok(list([op()])) : answer())
        const run = within(card).getByRole('button', { name: text.run })
        await user.click(run)
        expect((await within(card).findByRole('alert')).textContent, sentence).toBe(text[sentence])
        expect(document.body.textContent).not.toContain(MARK)

        answer = () => ok(op(), 202)
        await user.click(run)
        await waitFor(() => expect(within(card).queryByRole('alert'), sentence).toBeNull())
      }
    }
  })

  // [F1224-614]
  it('keeps a failure on its card until the next control', async () => {
    const two = [op(), op({ key: 'activity_digest' })]
    let fail = true
    respond = (method) => {
      if (method === 'GET') return ok(list(two))
      return fail ? ok({ error: 'already_running' }, 409) : ok(two[1])
    }
    open()
    const [first, second] = await screen.findAllByRole('article')
    const user = userEvent.setup()
    await user.click(within(first).getByRole('button', { name: 'Run once Weekly review' }))
    expect(await within(first).findByRole('alert')).toBeInTheDocument()
    expect(within(second).queryByRole('alert')).toBeNull()
    fail = false
    await user.click(within(second).getByRole('button', { name: 'Pause Activity digest' }))
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
  })

  // [F1224-615]
  it('shows settings and a dry run as a preview', async () => {
    const dry = EXAMPLE.dry_run!
    const HOSTILE = '<img src=x onerror=alert(1)> [a](http://b)'
    const cases = [
      {
        lng: 'zh-TW',
        settings: '看設定 每週回顧',
        facts: [
          ['能做的事', '提出知識提案'],
          ['一次的上限', '問模型 5 次、花 $0.0300、跑 5 分鐘，每次最多給模型 40000 個字'],
          ['版本', '1'],
        ],
        title: `試跑結果：${timeIn('zh-TW', dry.finished_at)}，花費 $0.0013`,
        note: '這些只是預覽，沒有存下來。',
        type: '知識',
        empty: {
          succeeded: '模型這次沒有提出任何提案。',
          nothing_to_do: '資料不夠，現在跑也不會有提案。',
          no_new_input: '沒有新資料，現在跑也不會有新的提案。',
          failed: '試跑失敗。',
          cancelled: '試跑被停止了。',
          interrupted: '試跑被中斷，伺服器重新啟動了。',
        },
        reason: '模型沒有成功回答（model_error）',
      },
      {
        lng: 'en',
        settings: 'Settings Weekly review',
        facts: [
          ['Can do', 'Propose knowledge'],
          ['Limits per run', '5 model calls, $0.0300, 5 minutes, and 40000 characters sent per call'],
          ['Version', '1'],
        ],
        title: `Dry run: ${timeIn('en', dry.finished_at)}, cost $0.0013`,
        note: 'This is only a preview. Nothing was saved.',
        type: 'Knowledge',
        empty: {
          succeeded: 'The model made no proposals this time.',
          nothing_to_do: 'Not enough data. A run now would propose nothing.',
          no_new_input: 'Nothing new. A run now would add no proposals.',
          failed: 'The dry run failed.',
          cancelled: 'The dry run was stopped.',
          interrupted: 'The dry run was interrupted by a server restart.',
        },
        reason: 'The model did not answer (model_error)',
      },
    ]
    const user = userEvent.setup()
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      let card = await cardFor()
      const toggle = within(card).getByRole('button', { name: c.settings })
      const panel = document.getElementById(toggle.getAttribute('aria-controls')!)!
      expect(toggle).toHaveAttribute('aria-expanded', 'false')
      expect(panel).not.toBeVisible()
      toggle.focus()
      await user.keyboard('{Enter}')
      expect(toggle).toHaveAttribute('aria-expanded', 'true')
      expect(panel).toBeVisible()
      const terms = [...panel.querySelectorAll('dt')].map((dt) => [dt.textContent, dt.nextElementSibling?.textContent])
      expect(terms).toEqual(c.facts)
      await user.keyboard(' ')
      expect(toggle).toHaveAttribute('aria-expanded', 'false')
      expect(panel).not.toBeVisible()

      const preview = within(card).getByRole('region', { name: c.title })
      expect(within(preview).getByText(c.note, { exact: true })).toBeInTheDocument()
      for (const text of [c.type, dry.items[0].title, dry.items[0].content]) {
        expect(within(preview).getByText(text, { exact: true })).toBeInTheDocument()
      }

      // What the model wrote is shown as written; a run in progress keeps the last preview.
      card = await cardFor({
        status: 'running',
        dry_run: { ...dry, items: [{ type: 'mystery', title: HOSTILE, content: HOSTILE }] },
      })
      expect(within(card).getAllByText(HOSTILE, { exact: true })).toHaveLength(2)
      expect(within(card).getByText('mystery', { exact: true })).toBeInTheDocument()
      expect(card.querySelector('img')).toBeNull()
      expect(within(card).getAllByRole('link')).toHaveLength(1) // the proposal count of the last run

      for (const [outcome, sentence] of Object.entries(c.empty)) {
        card = await cardFor({
          last_run: undefined,
          dry_run: { ...dry, outcome, error_code: outcome === 'failed' ? 'model_error' : undefined, items: [] },
        })
        const region = within(card).getByRole('region', { name: c.title })
        expect(within(region).getByText(sentence, { exact: true }), outcome).toBeInTheDocument()
        expect(within(region).queryByText(c.reason) !== null, outcome).toBe(outcome === 'failed')
        expect(within(region).queryByRole('list')).toBeNull()
      }

      card = await cardFor({ dry_run: undefined })
      expect(within(card).queryByRole('region')).toBeNull()
    }
  })

  // [F1224-616]
  it('failure stays local', async () => {
    const run: RunSummary = {
      id: 'r1',
      trigger_type: 'user_intent',
      status: 'completed',
      started_at: '2026-12-26T01:02:03.456Z',
      step_count: 1,
      models: ['row-r1'],
      cost_micro_usd: 873,
      cost_complete: true,
      actions: [],
      steps: [],
    }
    const four = ['activity_review', 'activity_digest', 'knowledge_digest', 'playbook_review'].map((key) => op({ key }))
    let operators: () => Response | Promise<Response> = () => ok(list(four))
    respond = (_method, path) => {
      if (path === '/api/operators') return operators()
      if (path === '/api/dashboard/ai-cost') return ok({ total_cost_usd: 0, by_model: [] })
      return ok({ runs: [run] })
    }
    const page = () =>
      render(
        <QueryClientProvider client={client}>
          <MemoryRouter>
            <RunsPage />
          </MemoryRouter>
        </QueryClientProvider>,
      )
    const cases = [
      {
        lng: 'zh-TW', panel: '操作員', history: '執行紀錄', retry: '重試',
        unreadable: '目前讀不到操作員。', stale: '更新失敗，下面是先前讀到的狀態。',
      },
      {
        lng: 'en', panel: 'Operators', history: 'Run history', retry: 'Retry',
        unreadable: 'The operators are not available right now.',
        stale: 'Could not refresh. This is the state read earlier.',
      },
    ]
    const broken: (() => Response | Promise<Response>)[] = [
      () => new Response('boom', { status: 500 }),
      () => ok({ operators: null }),
      () => Promise.reject(new TypeError('offline')),
    ]
    const user = userEvent.setup()
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      const panel = () => within(screen.getByRole('region', { name: c.panel }))
      const history = () => within(screen.getByRole('region', { name: c.history }))

      // While the first read is out: two placeholders and no alert.
      cleanup()
      client = newClient()
      operators = () => new Promise<Response>(() => {})
      page()
      expect(panel().getAllByRole('status')).toHaveLength(2)
      expect(panel().queryByRole('alert')).toBeNull()

      for (const failure of broken) {
        cleanup()
        client = newClient()
        operators = failure
        page()
        const alert = await panel().findByRole('alert')
        expect(alert.textContent).toBe(`${c.unreadable}${c.retry}`)
        expect(panel().queryByRole('article')).toBeNull()
        expect(panel().queryByRole('status')).toBeNull()
        expect(await history().findByRole('article')).toHaveTextContent('row-r1')

        operators = () => ok(list(four))
        await user.click(within(alert).getByRole('button', { name: c.retry }))
        await waitFor(() => expect(panel().getAllByRole('article')).toHaveLength(4))
        expect(screen.queryByRole('alert')).toBeNull()
      }

      // Read once, then a failed refresh: the four cards stay.
      operators = () => new Response('boom', { status: 500 })
      await act(async () => void (await client.invalidateQueries({ queryKey: ['operators'] })))
      const alert = await panel().findByRole('alert')
      expect(alert.textContent).toBe(`${c.stale}${c.retry}`)
      expect(panel().getAllByRole('article')).toHaveLength(4)
      const firstCard = panel().getAllByRole('article')[0]
      expect(alert.compareDocumentPosition(firstCard) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      operators = () => ok(list(four))
      await user.click(within(alert).getByRole('button', { name: c.retry }))
      await waitFor(() => expect(panel().queryByRole('alert')).toBeNull())
    }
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
