import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createElement } from 'react'
import type { ReactNode } from 'react'
import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { useApprovalDecisions, useApprovals, useRefetchApprovalsOnFocus, useRefreshApprovals } from './useApprovals'
import type { ApprovalView } from '../types/api'

vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), apiFetch: vi.fn() }))
import { ApiError, apiFetch } from '../lib/api'

const card = (over: Partial<ApprovalView> = {}): ApprovalView => ({
  id: 'a1',
  capability: 'create_task',
  capability_version: '1',
  args: { title: 'A' },
  target_hash: 'sha256:abc',
  state: 'awaiting',
  created_at: '2026-12-24T00:00:00Z',
  expires_at: '2099-01-01T00:00:00Z',
  decided_at: null,
  task_id: null,
  ...over,
})

// Same query defaults as main.tsx, except retry so a failure shows at once.
const appClient = () =>
  new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 30_000 } } })

const wrapperFor = (client: QueryClient) =>
  function Wrapper({ children }: { children: ReactNode }) {
    return createElement(QueryClientProvider, { client }, children)
  }

let list: ApprovalView[]
let post: (path: string) => Promise<unknown>

const calls = () => vi.mocked(apiFetch).mock.calls
const gets = () => calls().filter(([path]) => path === '/api/runtime/actions').length
const posts = () => calls().filter(([, init]) => init?.method === 'POST')

beforeEach(() => {
  list = [card()]
  post = () => Promise.resolve(card({ state: 'executed' }))
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string, init?: RequestInit) =>
    init?.method === 'POST' ? post(path) : Promise.resolve({ actions: list }),
  )
})

function setup(client = appClient()) {
  return renderHook(
    () => {
      useRefetchApprovalsOnFocus()
      return { query: useApprovals(), decisions: useApprovalDecisions(), refresh: useRefreshApprovals() }
    },
    { wrapper: wrapperFor(client) },
  )
}

const TASK_KEYS = [['presence', 'today'], ['tasks'], ['projects'], ['dashboard'], ['context', 'today']]

function seeded() {
  const client = appClient()
  for (const key of TASK_KEYS) client.setQueryData(key, {})
  return client
}

const invalidated = (client: QueryClient) => TASK_KEYS.map((key) => client.getQueryState(key)?.isInvalidated)

// [F1224-321] approve / reject are sent once, then the list is read again.
describe('useApprovals', () => {
  it('reads the list again when remounted within the stale time', async () => {
    const client = appClient()
    const first = setup(client)
    await waitFor(() => expect(first.result.current.query.data).toHaveLength(1))
    first.unmount()
    setup(client)
    await waitFor(() => expect(gets()).toBe(2))
  })

  it('reads the list again when the window gets focus', async () => {
    const { result } = setup()
    await waitFor(() => expect(result.current.query.data).toHaveLength(1))
    act(() => {
      window.dispatchEvent(new Event('focus'))
    })
    await waitFor(() => expect(gets()).toBe(2))
  })

  it('a refresh during a running read shows the answer asked for after it', async () => {
    const answers: ((v: unknown) => void)[] = []
    vi.mocked(apiFetch).mockImplementation(() => new Promise((resolve) => answers.push(resolve)))
    const { result } = setup()
    await waitFor(() => expect(answers).toHaveLength(1))
    act(() => {
      void result.current.refresh()
    })
    await waitFor(() => expect(answers).toHaveLength(2))
    await act(async () => {
      answers[1]({ actions: [card({ id: 'new' })] })
      answers[0]({ actions: [card({ id: 'old' })] })
    })
    await waitFor(() => expect(result.current.query.data?.[0].id).toBe('new'))
  })

  it('treats an answer without a list as a failure', async () => {
    vi.mocked(apiFetch).mockResolvedValue({ id: 'x' })
    const { result } = setup()
    await waitFor(() => expect(result.current.query.isError).toBe(true))
  })

  it('sends the hash on screen once for a double approve, then refetches and invalidates', async () => {
    const client = seeded()
    const { result } = setup(client)
    await waitFor(() => expect(result.current.query.data).toHaveLength(1))
    await act(async () => {
      await Promise.all([result.current.decisions.approve(card()), result.current.decisions.approve(card())])
    })
    expect(posts()).toEqual([
      ['/api/runtime/actions/a1/approve', { method: 'POST', body: '{"target_hash":"sha256:abc"}' }],
    ])
    expect(gets()).toBe(2)
    expect(invalidated(client)).toEqual([true, true, true, true, true])
  })

  it('sends one reject for a double reject and invalidates nothing', async () => {
    const client = seeded()
    const { result } = setup(client)
    await waitFor(() => expect(result.current.query.data).toHaveLength(1))
    await act(async () => {
      await Promise.all([result.current.decisions.reject(card()), result.current.decisions.reject(card())])
    })
    expect(posts()).toEqual([['/api/runtime/actions/a1/reject', { method: 'POST', body: '{}' }]])
    expect(gets()).toBe(2)
    expect(invalidated(client)).toEqual([false, false, false, false, false])
  })

  it('after a 409 reports the code, shows the server state and is no longer sending', async () => {
    const client = seeded()
    post = () => {
      list = [card({ state: 'rejected' })]
      return Promise.reject(new ApiError(409, '409: {"error":"already_decided"}'))
    }
    const { result } = setup(client)
    await waitFor(() => expect(result.current.query.data).toHaveLength(1))
    let outcome: unknown
    await act(async () => {
      outcome = await result.current.decisions.approve(card())
    })
    expect(outcome).toEqual({ ok: false, status: 409, code: 'already_decided' })
    await waitFor(() => expect(result.current.query.data?.[0].state).toBe('rejected'))
    expect(result.current.decisions.sending.size).toBe(0)
    expect(invalidated(client)).toEqual([false, false, false, false, false])
  })
})
