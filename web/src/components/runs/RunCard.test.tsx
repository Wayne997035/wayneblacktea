import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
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

  // [F1224-705] A status that is also the name of an Object property is just unknown.
  it('an odd status still draws the card', () => {
    const badge = (status: string) => {
      show({ status, actions: [] })
      return screen.getByText(status, { exact: true }).getAttribute('style')
    }
    const unknown = badge('paused')
    expect(unknown).toContain('--color-status-archived-bg')
    for (const status of ['constructor', '__proto__', 'toString']) {
      expect(badge(status), status).toBe(unknown)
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

  // [F1224-573]
  it('says what each action did', async () => {
    const actions = [
      { capability: 'create_task', status: 'pending', approval: 'awaiting' },
      { capability: 'create_task', status: 'pending', approval: 'expired' },
      { capability: 'get_progress', status: 'executed' },
      { capability: 'create_task', status: 'denied', error_code: 'user_rejected', approval: 'rejected' },
      { capability: 'list_recent_decisions', status: 'denied', error_code: 'policy_denied' },
      { capability: 'get_progress', status: 'failed', error_code: 'timeout' },
      { capability: 'get_progress', status: 'pending' },
      { capability: 'create_task', status: 'pending', approval: 'awaiting', error_code: 'target_changed' },
      { capability: 'send_email', status: 'executed' },
      { capability: 'constructor', status: 'executed' },
      { capability: 'get_progress', status: 'denied' },
    ]
    const cases = [
      {
        lng: 'zh-TW',
        none: '沒有用到工具',
        lines: [
          '建立任務：等你同意', '建立任務：過期了，沒有執行', '查目前進度：已執行', '建立任務：你拒絕了',
          '查最近的決策：被擋下（policy_denied）', '查目前進度：失敗（timeout）', '查目前進度：沒有留下結果',
          '建立任務：等你同意', 'send_email：已執行', 'constructor：已執行', '查目前進度：被擋下',
        ],
      },
      {
        lng: 'en',
        none: 'No tools used',
        lines: [
          'Create a task: waiting for you', 'Create a task: expired, not run', 'Check progress: done',
          'Create a task: you rejected it', 'Look up recent decisions: blocked (policy_denied)',
          'Check progress: failed (timeout)', 'Check progress: no result recorded', 'Create a task: waiting for you',
          'send_email: done', 'constructor: done', 'Check progress: blocked',
        ],
      },
    ]
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      show({ actions })
      expect(screen.getAllByRole('listitem').map((li) => li.textContent)).toEqual(c.lines)
      expect(has(c.none)).toBe(false)

      show({ actions: [] })
      expect(screen.queryAllByRole('listitem')).toHaveLength(0)
      expect(has(c.none)).toBe(true)
    }
  })

  // [F1224-573]
  it('asks for a decision only while one is waiting', async () => {
    const cases = [
      { lng: 'zh-TW', line: '有動作等你同意。', link: '到對話頁決定' },
      { lng: 'en', line: 'Something is waiting for your approval.', link: 'Decide on the chat page' },
    ]
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      show({ actions: [{ capability: 'create_task', status: 'pending', approval: 'awaiting' }] })
      expect(card().textContent).toContain(c.line)
      expect(screen.getByRole('link', { name: c.link })).toHaveAttribute('href', '/presence')
      for (const button of screen.queryAllByRole('button')) {
        expect(button.textContent).not.toMatch(/同意|拒絕|approve|reject/i)
      }

      for (const approval of ['expired', 'executed', 'rejected', undefined]) {
        show({ actions: [{ capability: 'create_task', status: 'pending', approval }] })
        expect(card().textContent, String(approval)).not.toContain(c.line)
        expect(screen.queryByRole('link'), String(approval)).toBeNull()
      }
    }
  })

  // [F1224-574]
  it('explains a failure with its code', async () => {
    const codes = [
      'model_error', 'model_refused', 'max_turns_exceeded', 'max_duration_exceeded', 'max_cost_exceeded',
      'provider_deadline_exceeded', 'duplicate_call_guard', 'context_compiler_unavailable',
    ]
    const cases = [
      {
        lng: 'zh-TW',
        none: '沒有留下原因',
        lines: [
          '模型沒有成功回答（model_error）', '模型拒絕回答（model_refused）', '步數用完了還沒答完（max_turns_exceeded）',
          '超過時間上限（max_duration_exceeded）', '超過花費上限（max_cost_exceeded）',
          '模型太久沒有回應（provider_deadline_exceeded）', '模型一直重複同樣的回答（duplicate_call_guard）',
          '背景資料整理失敗（context_compiler_unavailable）',
        ],
      },
      {
        lng: 'en',
        none: 'No reason was recorded',
        lines: [
          'The model did not answer (model_error)', 'The model refused to answer (model_refused)',
          'Ran out of steps before finishing (max_turns_exceeded)', 'Took longer than allowed (max_duration_exceeded)',
          'Cost more than allowed (max_cost_exceeded)',
          'The model took too long to respond (provider_deadline_exceeded)',
          'The model kept repeating the same answer (duplicate_call_guard)',
          'The background information could not be prepared (context_compiler_unavailable)',
        ],
      },
    ]
    const failed = (over: Partial<RunSummary>) =>
      show({ status: 'failed', finish_reason: undefined, error_code: undefined, actions: [], ...over })
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      codes.forEach((code, i) => {
        failed({ error_code: code })
        expect(has(c.lines[i]), code).toBe(true)
      })

      failed({ finish_reason: 'model_refused' })
      expect(has(c.lines[1])).toBe(true)
      failed({ finish_reason: 'model_refused', error_code: 'model_error' })
      expect(has(c.lines[0])).toBe(true)
      expect(has(c.lines[1])).toBe(false)
      failed({ error_code: 'brand_new_code' })
      expect(has('brand_new_code')).toBe(true)
      failed({})
      expect(has(c.none)).toBe(true)

      for (const [status, reason] of [['completed', 'stop'], ['cancelled', 'cancelled']]) {
        show({ status, finish_reason: reason, error_code: undefined, actions: [] })
        expect(card().textContent, status).not.toContain(reason)
        expect(has(c.none), status).toBe(false)
      }
    }
  })

  // [F1224-577]
  it('opens what happened with the keyboard', async () => {
    const fetched = vi.fn()
    vi.stubGlobal('fetch', fetched)
    for (const [lng, label] of [['zh-TW', '看經過'], ['en', 'See what happened']]) {
      await i18next.changeLanguage(lng)
      const user = userEvent.setup()
      show({ actions: [] })
      const button = screen.getByRole('button')
      const time = card().querySelector('time')!.textContent!
      expect(button.textContent).toBe(label)
      expect(button).toHaveAccessibleName(expect.stringContaining(label))
      expect(button).toHaveAccessibleName(expect.stringContaining(time))

      const panel = document.getElementById(button.getAttribute('aria-controls')!)!
      expect(panel).not.toBeNull()
      expect(panel).not.toBeVisible()
      expect(button).toHaveAttribute('aria-expanded', 'false')

      await user.tab()
      expect(button).toHaveFocus()
      await user.keyboard('{Enter}')
      expect(button).toHaveAttribute('aria-expanded', 'true')
      expect(panel).toBeVisible()
      await user.keyboard(' ')
      expect(button).toHaveAttribute('aria-expanded', 'false')
      expect(panel).toBeInTheDocument()
      expect(panel).not.toBeVisible()
    }
    expect(fetched).not.toHaveBeenCalled()
    vi.unstubAllGlobals()
  })

  // [F1224-577]
  it('words every step', async () => {
    const cases = [
      {
        lng: 'zh-TW',
        example: [
          '開始', '整理背景資料 · 不到 0.1 秒', '第 1 步：問模型 · claude-haiku-5-5 · 1.2 秒',
          '使用工具 · 建立任務 · 需要你同意才會執行 · 不到 0.1 秒', '結束',
        ],
        others: [
          '第 2 步：問模型 · m · 失敗（model_error） · 不到 0.1 秒',
          '第 3 步：問模型 · m · 失敗（max_cost_exceeded） · 0.1 秒',
          '整理背景資料 · 失敗',
          '使用工具 · 查目前進度 · 已執行',
          '使用工具 · 建立任務 · 被擋下（policy_denied）',
          '使用工具 · send_email · 失敗（timeout）',
          'verify',
        ],
        empty: '這一次沒有留下經過。',
      },
      {
        lng: 'en',
        example: [
          'Started', 'Gathered background information · under 0.1 s', 'Step 1: asked the model · claude-haiku-5-5 · 1.2 s',
          'Used a tool · Create a task · needs your approval first · under 0.1 s', 'Finished',
        ],
        others: [
          'Step 2: asked the model · m · failed (model_error) · under 0.1 s',
          'Step 3: asked the model · m · failed (max_cost_exceeded) · 0.1 s',
          'Gathered background information · failed',
          'Used a tool · Check progress · done',
          'Used a tool · Create a task · blocked (policy_denied)',
          'Used a tool · send_email · failed (timeout)',
          'verify',
        ],
        empty: 'No details were recorded this time.',
      },
    ]
    const others = [
      { type: 'model_call', duration_ms: 99, turn: 2, status: 'error', model: 'm', error_code: 'model_error', finish_reason: 'model_error' },
      { type: 'model_call', duration_ms: 100, turn: 3, status: 'error', model: 'm', finish_reason: 'max_cost_exceeded' },
      { type: 'context_compile', duration_ms: 0, status: 'error' },
      { type: 'capability', duration_ms: 0, status: 'executed', capability: 'get_progress' },
      { type: 'capability', duration_ms: 0, status: 'denied', capability: 'create_task', error_code: 'policy_denied' },
      { type: 'capability', duration_ms: 0, status: 'failed', capability: 'send_email', error_code: 'timeout' },
      { type: 'verify', duration_ms: 0 },
    ]
    const lines = async () => {
      await userEvent.setup().click(screen.getByRole('button'))
      return screen.queryAllByRole('listitem').map((li) => li.textContent)
    }
    for (const c of cases) {
      await i18next.changeLanguage(c.lng)
      show({ actions: [] })
      expect(await lines()).toEqual(c.example)
      show({ actions: [], steps: others })
      expect(await lines()).toEqual(c.others)
      show({ actions: [], steps: [] })
      expect(await lines()).toEqual([])
      expect(screen.getByText(c.empty)).toBeVisible()
    }
  })

  // [F1224-748] The trace is a snapshot: what the run did says how it ended.
  it('a step that needed approval says how it ended', async () => {
    const step = { type: 'capability', duration_ms: 0, status: 'pending', capability: 'create_task' }
    const action = (status: string, approval?: string, error_code?: string) => ({
      capability: 'create_task',
      status,
      approval,
      error_code,
    })
    const executed = action('executed', 'approved')
    const rejected = action('denied', 'rejected', 'user_rejected')
    const expired = action('pending', 'expired')

    const lines = async (actions: RunSummary['actions'], steps: RunSummary['steps'] = [step]) => {
      show({ actions, steps })
      await userEvent.setup().click(screen.getByRole('button'))
      // the trace is the last list on the card
      const trace = card().querySelector('ol')!
      return Array.from(trace.querySelectorAll('li'), (li) => li.textContent)
    }

    for (const c of [
      {
        lng: 'en',
        still: 'Used a tool · Create a task · needs your approval first',
        then: 'Used a tool · Create a task · needed your approval, then: ',
        states: ['done', 'you rejected it', 'expired, not run'],
      },
      {
        lng: 'zh-TW',
        still: '使用工具 · 建立任務 · 需要你同意才會執行',
        then: '使用工具 · 建立任務 · 需要你同意才會執行，後來：',
        states: ['已執行', '你拒絕了', '過期了，沒有執行'],
      },
    ]) {
      await i18next.changeLanguage(c.lng)
      for (const [i, one] of [executed, rejected, expired].entries()) {
        expect(await lines([one])).toEqual([c.then + c.states[i]])
      }
      expect(await lines([action('pending', 'awaiting')])).toEqual([c.still])
      expect(await lines([action('pending')])).toEqual([c.still])
      // the counts differ: no telling which step is which
      expect(await lines([executed], [step, step])).toEqual([c.still, c.still])
      expect(await lines([executed, rejected])).toEqual([c.still])
      // two of a name are matched in order
      expect(await lines([executed, rejected], [step, step])).toEqual([c.then + c.states[0], c.then + c.states[1]])
      expect(await lines([rejected, executed], [step, step])).toEqual([c.then + c.states[1], c.then + c.states[0]])
    }
  })
})
