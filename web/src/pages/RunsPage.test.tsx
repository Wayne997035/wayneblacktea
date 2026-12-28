import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import i18next from 'i18next'
import { RunsPage } from './RunsPage'
import type { RunSummary } from '../types/api'

const TEXT = [
  {
    lng: 'zh-TW',
    region: '執行紀錄',
    costScope: '上面這張是全部的 AI 用量，包含背景工作；執行紀錄裡的每一筆只算那一次。',
    label: '顯示',
    options: ['全部', '失敗的', '等你同意的', '有動作被擋下或被你拒絕的'],
  },
  {
    lng: 'en',
    region: 'Run history',
    costScope: 'The card above covers all AI usage, background jobs included. Each entry in the run history covers that run only.',
    label: 'Show',
    options: ['All', 'Failed', 'Waiting for you', 'With a blocked or rejected action'],
  },
]

const AI_COST = {
  total_cost_usd: 1.25,
  by_model: [{ model: 'claude-haiku-5-5', input_tokens: 10, output_tokens: 20, total_cost_usd: 1.25 }],
}

// Each row is told apart by its model name.
function run(id: string, over: Partial<RunSummary> = {}): RunSummary {
  return {
    id,
    trigger_type: 'user_intent',
    status: 'completed',
    started_at: '2026-12-26T01:02:03.456Z',
    step_count: 1,
    models: [`row-${id}`],
    cost_micro_usd: 873,
    cost_complete: true,
    actions: [],
    steps: [],
    ...over,
  }
}

const ok = (body: unknown) => new Response(JSON.stringify(body), { status: 200 })

let calls: string[] = []
let respond: (path: string) => Response | Promise<Response>
let client: QueryClient

// The defaults of main.tsx, apart from `retry`: the library's own defaults would
// hide a missing `staleTime` or `refetchOnWindowFocus` in the hook.
const newClient = () =>
  new QueryClient({
    defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 30_000 } },
  })

function open(entry = '/runs') {
  const router = createMemoryRouter([{ path: '/runs', element: <RunsPage /> }], { initialEntries: [entry] })
  const view = render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  return { router, view }
}

// Starts again with an empty cache in another language.
async function reset(lng: string) {
  cleanup()
  client = newClient()
  calls = []
  await i18next.changeLanguage(lng)
}

const runCalls = () => calls.filter((c) => c.startsWith('/api/runtime/runs'))
const shown = () => screen.queryAllByRole('article').map((a) => /row-\w+/.exec(a.textContent ?? '')?.[0])

// A response the test lets go of later.
function held() {
  let release: (response: Response) => void = () => {}
  const promise = new Promise<Response>((resolve) => {
    release = resolve
  })
  return { promise, release: (response: Response) => act(async () => release(response)) }
}

beforeEach(() => {
  calls = []
  client = newClient()
  respond = () => ok({ runs: [run('a')] })
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL) => {
      const path = String(input)
      calls.push(path)
      if (path === '/api/dashboard/ai-cost') return Promise.resolve(ok(AI_COST))
      // [F1224-616] The operator panel stays loading here: no cards, lists or buttons of its own.
      if (path === '/api/operators') return new Promise<Response>(() => {})
      return Promise.resolve(respond(path))
    }),
  )
})

afterEach(async () => {
  cleanup()
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

describe('RunsPage', () => {
  // [F1224-575]
  it('asks the server to filter', async () => {
    for (const c of TEXT) {
      await reset(c.lng)
      respond = () => ok({ runs: [run('a')] })
      const user = userEvent.setup()
      const { router } = open()
      await screen.findByRole('article')
      expect(runCalls()).toEqual(['/api/runtime/runs'])

      const select = screen.getByLabelText(c.label)
      expect(within(select).getAllByRole('option').map((o) => o.textContent)).toEqual(c.options)

      const filtered = held()
      respond = () => filtered.promise
      calls = []
      await user.selectOptions(select, 'failed')
      expect(runCalls()).toEqual(['/api/runtime/runs?filter=failed'])
      expect(router.state.location.search).toBe('?filter=failed')
      expect(router.state.historyAction).toBe('REPLACE')
      expect(shown()).toEqual([])
      await filtered.release(ok({ runs: [run('f')] }))
      await waitFor(() => expect(shown()).toEqual(['row-f']))

      respond = () => ok({ runs: [run('a')] })
      await user.selectOptions(screen.getByLabelText(c.label), c.options[0])
      expect(router.state.location.search).toBe('')

      await reset(c.lng)
      open('/runs?filter=bogus')
      await screen.findByRole('article')
      expect(runCalls()).toEqual(['/api/runtime/runs'])
      expect(screen.getByLabelText(c.label)).toHaveValue('')
    }
  })

  // [F1224-575]
  it('shows whatever the server returns for a filter', async () => {
    respond = () =>
      ok({
        runs: [
          run('old', { status: 'completed', started_at: '2026-12-01T00:00:00Z' }),
          run('new', { status: 'failed', started_at: '2026-12-20T00:00:00Z' }),
        ],
      })
    open('/runs?filter=failed')
    await screen.findAllByRole('article')
    expect(runCalls()).toEqual(['/api/runtime/runs?filter=failed'])
    expect(shown()).toEqual(['row-old', 'row-new'])
  })

  // [F1224-572]
  it('shows the thirty day total and what it covers', async () => {
    for (const c of TEXT) {
      await reset(c.lng)
      respond = () => ok({ runs: [run('a'), run('b')], next_cursor: 'n' })
      open()
      await screen.findAllByRole('article')
      const total = await screen.findByLabelText(i18next.t('dashboard.aiCost.totalCost', { cost: '$1.25' }))
      const scope = screen.getByText(c.costScope, { exact: true })
      const regions = screen.getAllByRole('region')
      // [F1224-616] The operator panel, then the run history.
      expect(regions).toHaveLength(2)
      const [operators, region] = regions
      expect(operators).toHaveAccessibleName(c.lng === 'en' ? 'Operators' : '操作員')
      expect(region).toHaveAccessibleName(c.region)

      expect(total.compareDocumentPosition(scope) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      expect(scope.nextElementSibling).toBe(operators)
      expect(operators.nextElementSibling).toBe(region)
      expect(region).toContainElement(screen.getByLabelText(c.label))
      expect(region).toContainElement(within(region).getByRole('list'))

      const toggle = c.lng === 'en' ? 'See what happened' : '看經過'
      const more = c.lng === 'en' ? 'Load more' : '載入更多'
      expect(within(region).getAllByRole('button').map((b) => b.textContent)).toEqual([toggle, toggle, more])
    }
  })

  // [F1224-576]
  it('loads more with the cursor it was given', async () => {
    for (const [lng, more] of [['zh-TW', '載入更多'], ['en', 'Load more']]) {
      for (const [entry, query] of [['/runs', '?'], ['/runs?filter=failed', '?filter=failed&']]) {
        await reset(lng)
        const next = held()
        respond = (path) =>
          path.includes('cursor=') ? next.promise : ok({ runs: [run('a')], next_cursor: 'a/1+b' })
        const user = userEvent.setup()
        open(entry)
        const button = await screen.findByRole('button', { name: more })
        await user.click(button)
        expect(runCalls()[runCalls().length - 1]).toBe(`/api/runtime/runs${query}cursor=a%2F1%2Bb`)
        expect(button).toBeDisabled()
        expect(button).toHaveAttribute('aria-busy', 'true')
        await next.release(ok({ runs: [run('b')] }))
        await waitFor(() => expect(shown()).toEqual(['row-a', 'row-b']))
        expect(screen.queryByRole('button', { name: more })).toBeNull()
      }
    }
  })

  // [F1224-576]
  it('keeps the rows when the next page fails', async () => {
    const cases = [
      { lng: 'zh-TW', more: '載入更多', retry: '重試', failed: '載入更多失敗。', unreadable: '目前讀不到執行紀錄。' },
      { lng: 'en', more: 'Load more', retry: 'Retry', failed: 'Could not load more.', unreadable: 'The run history is not available right now.' },
    ]
    for (const c of cases) {
      await reset(c.lng)
      let broken = true
      respond = (path) => {
        if (!path.includes('cursor=')) return ok({ runs: [run('a')], next_cursor: 'n' })
        return broken ? new Response('boom', { status: 500 }) : ok({ runs: [run('b')] })
      }
      const user = userEvent.setup()
      open()
      await user.click(await screen.findByRole('button', { name: c.more }))
      const alert = await screen.findByRole('alert')
      expect(alert.textContent).toBe(`${c.failed}${c.retry}`)
      expect(shown()).toEqual(['row-a'])
      expect(screen.queryByText(c.unreadable)).toBeNull()

      broken = false
      await user.click(within(alert).getByRole('button', { name: c.retry }))
      await waitFor(() => expect(shown()).toEqual(['row-a', 'row-b']))
      expect(screen.queryByRole('alert')).toBeNull()
    }
  })

  // [F1224-576]
  it('tells loading, empty and unreadable apart', async () => {
    const cases = [
      {
        lng: 'zh-TW', retry: '重試', unreadable: '目前讀不到執行紀錄。',
        empty: '還沒有執行紀錄。到對話頁問一句，這裡就會多一筆。', filtered: '沒有符合的紀錄。',
      },
      {
        lng: 'en', retry: 'Retry', unreadable: 'The run history is not available right now.',
        empty: 'Nothing here yet. Ask something on the chat page and it will show up.', filtered: 'Nothing matches.',
      },
    ]
    const region = () => within(screen.getByRole('region', { name: /^(執行紀錄|Run history)$/ }))
    for (const c of cases) {
      await reset(c.lng)
      const first = held()
      respond = () => first.promise
      open()
      expect(region().getAllByRole('status')).toHaveLength(3)
      expect(screen.queryByText(c.empty)).toBeNull()
      await first.release(ok({ runs: [] }))
      expect(await screen.findByText(c.empty)).toBeInTheDocument()
      expect(region().queryByRole('status')).toBeNull()

      await reset(c.lng)
      respond = () => ok({ runs: [] })
      open('/runs?filter=denied')
      expect(await screen.findByText(c.filtered)).toBeInTheDocument()
      expect(screen.queryByText(c.empty)).toBeNull()

      for (const broken of [() => new Response('boom', { status: 500 }), () => ok({ runs: null })]) {
        await reset(c.lng)
        respond = broken
        const user = userEvent.setup()
        open()
        const alert = await screen.findByRole('alert')
        expect(alert.textContent).toBe(`${c.unreadable}${c.retry}`)
        expect(screen.queryByText(c.empty)).toBeNull()
        respond = () => ok({ runs: [run('a')] })
        await user.click(within(alert).getByRole('button', { name: c.retry }))
        await waitFor(() => expect(shown()).toEqual(['row-a']))
        expect(screen.queryByRole('alert')).toBeNull()
      }
    }
  })

  // [F1224-576]
  it('reads again on every visit', async () => {
    const cases = [
      { lng: 'zh-TW', label: '顯示', retry: '重試', failed: '更新失敗，下面是先前讀到的內容。' },
      { lng: 'en', label: 'Show', retry: 'Retry', failed: 'Could not refresh. This is what was read earlier.' },
    ]
    const all = () => calls.filter((path) => path === '/api/runtime/runs').length
    const comeBack = () => act(async () => void window.dispatchEvent(new Event('visibilitychange')))
    for (const c of cases) {
      await reset(c.lng)
      respond = () => ok({ runs: [run('a')] })
      const user = userEvent.setup()
      const { view } = open()
      await screen.findByRole('article')
      expect(all()).toBe(1)

      view.unmount()
      open()
      await waitFor(() => expect(all()).toBe(2))

      await user.selectOptions(screen.getByLabelText(c.label), 'failed')
      await waitFor(() => expect(calls).toContain('/api/runtime/runs?filter=failed'))
      await screen.findByRole('article')
      await user.selectOptions(screen.getByLabelText(c.label), '')
      await waitFor(() => expect(all()).toBe(3))

      await comeBack()
      await waitFor(() => expect(all()).toBe(4))

      respond = () => new Response('boom', { status: 500 })
      await comeBack()
      const alert = await screen.findByRole('alert')
      expect(alert.textContent).toBe(`${c.failed}${c.retry}`)
      expect(shown()).toEqual(['row-a'])

      respond = () => ok({ runs: [run('a')] })
      await user.click(within(alert).getByRole('button', { name: c.retry }))
      await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
      expect(shown()).toEqual(['row-a'])
    }
  })
})
