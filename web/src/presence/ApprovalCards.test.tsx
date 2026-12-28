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
/** The button that holds the requests handled before the page was opened. */
const foldToggle = () => screen.findByRole('button', { name: /handled in the past 24 hours/ })
const unfold = async () => fireEvent.click(await foldToggle())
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
    await unfold()
    expect(screen.getByText(text)).toBeVisible()
    noButtons()
  })

  it('links a created task to the task page', async () => {
    list = [card({ state: 'executed', task_id: 't1' })]
    renderCards()
    await unfold()
    const link = screen.getByRole('link', { name: en.approvals.openTasks })
    expect(link).toHaveAttribute('href', '/gtd')
    // [F1224-749]
    expect(link).toHaveClass('min-h-11')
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

// [F1224-743] A request that is over takes one line.
describe('ApprovalCards handled requests', () => {
  const lineOf = (id: string) => document.querySelector<HTMLElement>(`[data-approval="${id}"]`)!

  it('a handled request is one line and older ones are folded', async () => {
    const title = '<b>bold</b> https://example.com'
    list = [
      card({ id: 'old', state: 'executed', args: { title } }),
      card({ id: 'odd', state: 'rejected', args: ['hidden'] }),
      card({ id: 'new' }),
    ]
    post = () => {
      list = [list[0], list[1], card({ id: 'new', state: 'executed' })]
      return Promise.resolve(list[2])
    }
    renderCards()
    const toggle = await screen.findByRole('button', { name: '2 handled in the past 24 hours' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(lineOf('old')).not.toBeVisible()
    // only the card that waits is a card
    expect(screen.getAllByRole('article')).toHaveLength(1)

    fireEvent.click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(lineOf('old')).toBeVisible()
    expect(within(lineOf('old')).getByText(`Create task: ${title}`)).toBeInTheDocument()
    expect(lineOf('old').querySelector('b, button, dl')).toBeNull()
    expect(lineOf('old').querySelectorAll('a')).toHaveLength(1)
    expect(lineOf('odd').textContent).toBe(`Create task ${en.approvals.rejected}`)
    fireEvent.click(toggle)

    // handled here: the line stays out in the open
    fireEvent.click(approveBtn())
    await waitFor(() => expect(screen.queryByRole('article')).toBeNull())
    expect(lineOf('new')).toBeVisible()
    expect(lineOf('old')).not.toBeVisible()
    expect(toggle).toHaveTextContent('2 handled')
    expect(screen.getByRole('region', { name: en.approvals.settledRegion })).toContainElement(lineOf('new'))
    expect(screen.queryByRole('region', { name: en.approvals.region })).toBeNull()
  })

  /** What a browser does when the focused button is disabled; jsdom does not. */
  const dropFocus = () => {
    const passing = document.createElement('button')
    document.body.append(passing)
    passing.focus()
    passing.remove()
  }

  /** Presses a button and holds the answer until `release` is called. */
  async function press(button: () => HTMLElement, answer: () => Promise<unknown>, elsewhere?: HTMLElement) {
    let release!: () => void
    const held = new Promise<void>((resolve) => (release = resolve))
    post = () => held.then(answer)
    await shown()
    button().focus()
    fireEvent.click(button())
    dropFocus()
    expect(document.activeElement).toBe(document.body)
    elsewhere?.focus()
    await act(async () => {
      release()
      await vi.advanceTimersByTimeAsync(50)
    })
  }

  const decidedAs = (state: 'executed' | 'rejected') => () => {
    list = [card({ state })]
    return Promise.resolve(list[0])
  }

  it('the focus goes to the result, or back to the button', async () => {
    for (const [button, state] of [
      [approveBtn, 'executed'],
      [rejectBtn, 'rejected'],
    ] as const) {
      list = [card()]
      const view = renderCards()
      await press(button, decidedAs(state))
      await waitFor(() => expect(screen.queryByRole('article')).toBeNull())
      expect(document.activeElement).toBe(lineOf('a1'))
      view.unmount()
    }

    for (const [button, error] of [
      [approveBtn, httpError(500, 'boom')],
      [rejectBtn, httpError(500, 'boom')],
      [approveBtn, httpError(409, 'target_changed')],
    ] as const) {
      list = [card()]
      const view = renderCards()
      await press(button, () => Promise.reject(error))
      await waitFor(() => expect(button()).toBeEnabled())
      expect(document.activeElement).toBe(button())
      view.unmount()
    }

    const field = document.createElement('input')
    document.body.append(field)
    for (const answer of [decidedAs('executed'), () => Promise.reject(httpError(500, 'boom'))]) {
      list = [card()]
      const view = renderCards()
      await press(approveBtn, answer, field)
      expect(document.activeElement).toBe(field)
      view.unmount()
    }
    field.remove()
  })
})
