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
})
