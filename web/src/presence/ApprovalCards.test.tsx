import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { ApprovalCards } from './ApprovalCards'
import type { ApprovalView } from '../types/api'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), apiFetch: vi.fn() }))
import { ApiError, apiFetch } from '../lib/api'

const LONG = `first <script>alert(1)</script> & **bold** https://example.com\n${'長'.repeat(2000)}\n\u3000last line `

const card = (over: Partial<ApprovalView> = {}): ApprovalView => ({
  id: 'a1',
  capability: 'create_task',
  capability_version: '1',
  args: { title: 'A <b>&', description: LONG, due_date: '2026-12-25' },
  target_hash: 'sha256:abc',
  state: 'awaiting',
  created_at: '2026-12-24T00:00:00Z',
  expires_at: '2026-12-25T06:00:00Z',
  decided_at: null,
  task_id: null,
  ...over,
})

let list: ApprovalView[]
let post: (path: string) => Promise<unknown>
let get: () => Promise<unknown>

const posts = () => vi.mocked(apiFetch).mock.calls.filter(([, init]) => init?.method === 'POST')

const httpError = (status: number, code: string) => new ApiError(status, `${status}: {"error":"${code}"}`)

beforeEach(async () => {
  // The clock is 2026-12-24 14:00 in Taipei; timers still run.
  vi.useFakeTimers({ shouldAdvanceTime: true })
  vi.setSystemTime(new Date('2026-12-24T06:00:00Z'))
  await i18next.changeLanguage('en')
  list = [card()]
  post = () => Promise.resolve(card({ state: 'executed' }))
  get = () => Promise.resolve({ actions: list })
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((path: string, init?: RequestInit) =>
    init?.method === 'POST' ? post(path) : get(),
  )
})

afterEach(async () => {
  vi.useRealTimers()
  vi.unstubAllEnvs()
  await i18next.changeLanguage('en')
})

function renderCards() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 30_000 } },
  })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ApprovalCards />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const approveBtn = () => screen.getByRole('button', { name: en.approvals.approve })
const rejectBtn = () => screen.getByRole('button', { name: en.approvals.reject })
const noButtons = () => {
  expect(screen.queryByRole('button', { name: en.approvals.approve })).toBeNull()
  expect(screen.queryByRole('button', { name: en.approvals.reject })).toBeNull()
}
const shown = () => screen.findByRole('article')
const value = (field: string) => screen.getByRole('article').querySelector(`[data-field="${field}"]`)!

// [F1224-320] The card shows everything the server sent, as plain text.
describe('ApprovalCards content', () => {
  it('shows the capability name, every argument in full, and the deadline', async () => {
    renderCards()
    const article = await shown()
    expect(within(article).getByRole('heading', { name: 'Create task' })).toBeInTheDocument()
    expect(value('title').textContent).toBe('A <b>&')
    expect(value('description').textContent).toBe(LONG)
    expect(article.querySelector('script, b, a')).toBeNull()
    expect(article).toHaveTextContent(en.approvals.expiresAt.replace('{{time}}', '').trim())
    expect(approveBtn()).toBeEnabled()
    expect(rejectBtn()).toBeEnabled()
  })

  it('never clips a value', async () => {
    renderCards()
    const article = await shown()
    for (const field of ['title', 'description', 'due_date']) {
      const el = value(field)
      expect(el.className).toContain('whitespace-pre-wrap')
      expect(el.className).toContain('break-words')
      for (let node: Element | null = el; node && node !== article.parentElement; node = node.parentElement) {
        expect(node.className).not.toMatch(/truncate|line-clamp-|max-h-|overflow-hidden/)
      }
    }
  })

  it('writes the due date with its weekday without the browser zone moving it', async () => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    expect(new Date('2026-12-25T00:00:00Z').getDate()).toBe(24)
    renderCards()
    await shown()
    expect(value('due_date')).toHaveTextContent('Friday')
    expect(value('due_date')).toHaveTextContent('December 25')
    await act(async () => {
      await i18next.changeLanguage('zh-TW')
    })
    expect(value('due_date')).toHaveTextContent('25日')
    expect(value('due_date')).toHaveTextContent('星期五')
    expect(screen.getByRole('heading', { name: zhTW.approvals.capability.create_task })).toBeInTheDocument()
  })

  it.each([
    ['2026-12-24T16:30:00Z', '2026-12-24', true],
    ['2026-12-24T15:59:59Z', '2026-12-24', false],
    ['2026-12-24T06:00:00Z', '2026-12-23', true],
  ])('at %s a due date of %s is marked as passed: %s, and can still be approved', async (now, due, passed) => {
    vi.setSystemTime(new Date(now))
    list = [card({ args: { title: 'A', due_date: due } })]
    renderCards()
    await shown()
    expect(screen.queryByText(en.approvals.datePassed) !== null).toBe(passed)
    expect(approveBtn()).toBeEnabled()
  })

  it.each([
    ['an unknown capability', { capability: 'delete_all' }],
    ['an unknown field', { args: { title: 'A', area: 'hidden' } }],
    ['a field that is not text', { args: { title: 'A', description: { x: 'hidden' } } }],
    ['a date that does not exist', { args: { title: 'A', due_date: '2026-02-30' } }],
    ['no title', { args: { description: 'hidden' } }],
    ['arguments that are not an object', { args: ['hidden'] }],
  ])('offers no approve button for %s', async (_name, over) => {
    list = [card(over)]
    renderCards()
    const article = await shown()
    expect(screen.queryByRole('button', { name: en.approvals.approve })).toBeNull()
    expect(rejectBtn()).toBeEnabled()
    expect(article).toHaveTextContent(en.approvals.unknown)
  })

  it('still prints the value of a field it does not know', async () => {
    list = [card({ args: { title: 'A', area: 'secret area' } })]
    renderCards()
    await shown()
    expect(value('area')).toHaveTextContent('secret area')
  })

  it('has the same approval keys in both languages', () => {
    const flatten = (o: unknown, prefix: string): string[] =>
      typeof o === 'object' && o !== null
        ? Object.entries(o).flatMap(([k, v]) => flatten(v, `${prefix}.${k}`))
        : [prefix]
    expect(flatten(zhTW.approvals, '').sort()).toEqual(flatten(en.approvals, '').sort())
  })
})

// [F1224-322] Decided, expired and changed cards.
describe('ApprovalCards states', () => {
  it.each([
    ['executed', en.approvals.executed],
    ['rejected', en.approvals.rejected],
    ['expired', en.approvals.expired],
  ] as const)('%s shows its result and no buttons', async (state, text) => {
    list = [card({ state })]
    renderCards()
    const article = await shown()
    expect(within(article).getByRole('status')).toHaveTextContent(text)
    noButtons()
  })

  it('links a created task to the task page', async () => {
    list = [card({ state: 'executed', task_id: 't1' })]
    renderCards()
    await shown()
    expect(screen.getByRole('link', { name: en.approvals.openTasks })).toHaveAttribute('href', '/gtd')
  })

  it('disables both buttons when an open page passes the deadline', async () => {
    list = [card({ expires_at: '2026-12-24T06:00:30Z' })]
    renderCards()
    await shown()
    expect(approveBtn()).toBeEnabled()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(31_000)
    })
    expect(approveBtn()).toBeDisabled()
    expect(rejectBtn()).toBeDisabled()
    expect(vi.mocked(apiFetch)).toHaveBeenCalledTimes(1)
  })

  it('keeps the changed notice and the buttons after the list is read again', async () => {
    post = () => Promise.reject(httpError(409, 'target_changed'))
    renderCards()
    await shown()
    fireEvent.click(approveBtn())
    expect(await screen.findByText(en.approvals.targetChanged)).toBeInTheDocument()
    await waitFor(() => expect(approveBtn()).toBeEnabled())
    expect(vi.mocked(apiFetch).mock.calls).toHaveLength(3)
    act(() => {
      window.dispatchEvent(new Event('focus'))
    })
    await waitFor(() => expect(vi.mocked(apiFetch).mock.calls).toHaveLength(4))
    expect(screen.getByText(en.approvals.targetChanged)).toBeInTheDocument()
    expect(screen.queryByText(en.approvals.tryAgain)).toBeNull()
  })

  it('shows what the other side decided after a 409', async () => {
    post = () => {
      list = [card({ state: 'rejected' })]
      return Promise.reject(httpError(409, 'already_decided'))
    }
    renderCards()
    await shown()
    fireEvent.click(approveBtn())
    expect(await screen.findByText(en.approvals.rejected)).toBeInTheDocument()
    noButtons()
    expect(screen.queryByText(en.approvals.tryAgain)).toBeNull()
  })

  it('shows expired after a 410', async () => {
    post = () => {
      list = [card({ state: 'expired' })]
      return Promise.reject(httpError(410, 'approval_expired'))
    }
    renderCards()
    await shown()
    fireEvent.click(approveBtn())
    expect(await screen.findByText(en.approvals.expired)).toBeInTheDocument()
    noButtons()
    expect(screen.queryByText(en.approvals.tryAgain)).toBeNull()
  })

  it.each([
    ['approve', 503],
    ['reject', 503],
    ['approve', 500],
    ['reject', 404],
  ] as const)('%s answering %i says try again and can be pressed again', async (verb, status) => {
    post = () => Promise.reject(httpError(status, 'approval_unavailable'))
    renderCards()
    await shown()
    const button = verb === 'approve' ? approveBtn : rejectBtn
    fireEvent.click(button())
    expect(await screen.findByText(en.approvals.tryAgain)).toHaveAttribute('role', 'status')
    expect(button()).toBeEnabled()
    fireEvent.click(button())
    await waitFor(() => expect(posts()).toHaveLength(2))
  })
})

// [F1224-321] One decision, one request.
describe('ApprovalCards sending', () => {
  const never = () => new Promise<never>(() => {})

  it('disables both buttons while an approval is on its way', async () => {
    post = never
    renderCards()
    await shown()
    fireEvent.click(approveBtn())
    expect(approveBtn()).toBeDisabled()
    expect(rejectBtn()).toBeDisabled()
  })

  it.each(['approve', 'reject'] as const)('a fast double click on %s sends one request', async (verb) => {
    post = never
    renderCards()
    await shown()
    const button = verb === 'approve' ? approveBtn() : rejectBtn()
    fireEvent.click(button)
    fireEvent.click(button)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50)
    })
    expect(posts()).toHaveLength(1)
  })

  it('a second card does not release the first one', async () => {
    post = never
    list = [card({ id: 'a' }), card({ id: 'b' })]
    renderCards()
    await waitFor(() => expect(screen.getAllByRole('article')).toHaveLength(2))
    const [a, b] = screen.getAllByRole('article').map((el) => within(el))
    const approveA = a.getByRole('button', { name: en.approvals.approve })
    fireEvent.click(approveA)
    fireEvent.click(b.getByRole('button', { name: en.approvals.approve }))
    expect(approveA).toBeDisabled()
    fireEvent.click(approveA)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50)
    })
    expect(posts().map(([path]) => path)).toEqual([
      '/api/runtime/actions/a/approve',
      '/api/runtime/actions/b/approve',
    ])
  })
})

describe('ApprovalCards load failure', () => {
  // [F1224-322]
  it('says the list could not be read and retries on request', async () => {
    get = () => Promise.reject(new Error('503: down'))
    renderCards()
    expect(await screen.findByRole('status')).toHaveTextContent(en.approvals.loadFailed)
    expect(screen.queryByRole('alert')).toBeNull()
    get = () => Promise.resolve({ actions: list })
    fireEvent.click(screen.getByRole('button', { name: en.approvals.retry }))
    await shown()
    expect(screen.queryByText(en.approvals.loadFailed)).toBeNull()
  })

  // [F1224-322]
  it('keeps the cards and the changed notice when a later read fails', async () => {
    post = () => {
      get = () => Promise.reject(new Error('503: down'))
      return Promise.reject(httpError(409, 'target_changed'))
    }
    renderCards()
    await shown()
    fireEvent.click(approveBtn())
    expect(await screen.findByText(en.approvals.loadFailed)).toBeInTheDocument()
    expect(screen.getByRole('article')).toBeInTheDocument()
    expect(screen.getByText(en.approvals.targetChanged)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: en.approvals.retry })).toBeInTheDocument()
  })

  it('draws nothing when there is no card', async () => {
    list = []
    const { container } = renderCards()
    await waitFor(() => expect(vi.mocked(apiFetch)).toHaveBeenCalled())
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10)
    })
    expect(container).toBeEmptyDOMElement()
  })
})
