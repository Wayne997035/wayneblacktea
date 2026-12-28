import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { NoticeLine } from './NoticeLine'
import type { TodayNotice } from '../types/api'

let todayReads: { status: number; notice?: unknown }[] = []
let todayCount = 0
let client: QueryClient
let posts: string[] = []
let postStatus = 204
/** When set, reads of today after the first wait for it. */
let holdReread: Promise<void> | null = null
/** When set, a POST waits for it before answering. */
let holdPost: Promise<void> | null = null

/** Answers reads of today in order; the last answer repeats. */
function fakeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const method = init?.method ?? 'GET'
  const path = String(input)
  if (method === 'GET' && path === '/api/today') {
    const read = todayReads[Math.min(todayCount, todayReads.length - 1)]
    todayCount++
    const body = read.status === 200 ? JSON.stringify({ notice: read.notice }) : 'boom'
    const response = new Response(body, { status: read.status })
    if (holdReread && todayCount > 1) return holdReread.then(() => response)
    return Promise.resolve(response)
  }
  if (method === 'POST' && path === '/api/attention/mutes') {
    posts.push(String(init?.body))
    const answer = new Response(postStatus === 204 ? null : 'boom', { status: postStatus })
    return (holdPost ?? Promise.resolve()).then(() => answer)
  }
  return Promise.reject(new Error(`unexpected ${method} ${path}`))
}

function renderLine() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <NoticeLine />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const serve = (notice: unknown) => {
  todayReads = [{ status: 200, notice }]
}
const region = () => screen.findByRole('region', { name: i18next.t('notice.region') })

beforeEach(() => {
  todayReads = []
  todayCount = 0
  posts = []
  postStatus = 204
  holdReread = null
  holdPost = null
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
})

afterEach(async () => {
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

const due = (when: string, count: number): TodayNotice => ({
  key: `due:7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11:2026-12-24`,
  kind: 'due',
  when,
  title: 'Renew domain',
  count,
})

interface Case {
  name: string
  notice: TodayNotice
  en: string
  zh: string
  to: string | null
}

const CASES: Case[] = [
  {
    name: 'due overdue',
    notice: due('overdue', 0),
    en: '“Renew domain” is overdue',
    zh: '「Renew domain」已逾期',
    to: '/gtd',
  },
  {
    name: 'due today with others',
    notice: due('today', 2),
    en: '“Renew domain” is due today (and 2 more)',
    zh: '「Renew domain」今天到期（另有 2 件）',
    to: '/gtd',
  },
  {
    name: 'due tomorrow',
    notice: due('tomorrow', 0),
    en: '“Renew domain” is due tomorrow',
    zh: '「Renew domain」明天到期',
    to: '/gtd',
  },
  {
    name: 'known setup',
    notice: { key: 'setup:llm_down:2026-12-24', kind: 'setup', ref: 'llm_down', title: 'server text', count: 0 },
    en: 'Every AI provider keeps failing',
    zh: '所有 AI 供應商持續失敗',
    to: null,
  },
  {
    name: 'unknown setup',
    notice: { key: 'setup:new_thing:2026-12-24', kind: 'setup', ref: 'new_thing', title: 'Do the new thing', count: 0 },
    en: 'Do the new thing',
    zh: 'Do the new thing',
    to: null,
  },
  {
    name: 'job failed',
    notice: {
      key: 'job_failed:daily-notion-briefing:2026-12-24',
      kind: 'job_failed',
      ref: 'daily-notion-briefing',
      count: 0,
    },
    en: 'The Notion morning briefing failed in the last 24 hours',
    zh: 'Notion 早報在過去 24 小時內執行失敗',
    to: null,
  },
  {
    name: 'proposals waiting',
    notice: { key: 'proposals_waiting:2026-52', kind: 'proposals_waiting', count: 6 },
    en: '6 proposals have been waiting for you for more than 3 days',
    zh: '有 6 件提案等你超過 3 天',
    to: '/proposals',
  },
  {
    name: 'tasks stale',
    notice: { key: 'tasks_stale:2026-52', kind: 'tasks_stale', count: 4 },
    en: '4 tasks assigned to you have not moved for more than 7 days',
    zh: '有 4 件指派給你的任務超過 7 天沒動',
    to: '/gtd',
  },
]

async function expectSentence(notice: TodayNotice, sentence: string, to: string | null) {
  serve(notice)
  const view = renderLine()
  const line = await region()
  expect(line.querySelector('p')?.textContent).toBe(sentence)
  const link = within(line).queryByRole('link')
  if (to === null) {
    expect(link).toBeNull()
  } else {
    expect(link).toHaveAttribute('href', to)
    // [F1224-749]
    expect(link).toHaveClass('inline-flex', 'items-center', 'min-h-11')
    // the whole sentence, the count included, is the link
    expect(link?.textContent).toBe(sentence)
  }
  view.unmount()
  todayCount = 0
}

describe('NoticeLine wording', () => {
  // [F1224-485]
  it('words every kind in both languages', async () => {
    for (const lng of ['en', 'zh-TW'] as const) {
      await i18next.changeLanguage(lng)
      for (const c of CASES) {
        await expectSentence(c.notice, lng === 'en' ? c.en : c.zh, c.to)
      }
    }
    await i18next.changeLanguage('en')
    await expectSentence(
      { key: 'proposals_waiting:2026-52', kind: 'proposals_waiting', count: 1 },
      '1 proposal has been waiting for you for more than 3 days',
      '/proposals',
    )
    await expectSentence(
      { key: 'tasks_stale:2026-52', kind: 'tasks_stale', count: 1 },
      '1 task assigned to you has not moved for more than 7 days',
      '/gtd',
    )
    await expectSentence(
      { key: 'job_failed:nightly-x:2026-12-24', kind: 'job_failed', ref: 'nightly-x', count: 0 },
      'nightly-x failed in the last 24 hours',
      null,
    )
  })

  // [F1224-485]
  it('renders title as text', async () => {
    const title = '<img src=x onerror=alert(1)> $t(today.doing) {{count}}'
    serve({ ...due('today', 0), title })
    renderLine()
    const line = await region()
    expect(line.querySelector('p')?.textContent).toBe(`“${title}” is due today`)
    expect(document.querySelector('img')).toBeNull()
  })
})

const FIRST = due('today', 0)
const NEXT: TodayNotice = { key: 'proposals_waiting:2026-52', kind: 'proposals_waiting', count: 6 }
const FIRST_TEXT = '“Renew domain” is due today'
const NEXT_TEXT = '6 proposals have been waiting for you for more than 3 days'
const button = (name: string) => screen.getByRole('button', { name })

describe('NoticeLine buttons', () => {
  // [F1224-486]
  it.each([
    ['Got it', `{"key":"${FIRST.key}","mode":"ack"}`],
    ['Remind me tomorrow', `{"key":"${FIRST.key}","mode":"tomorrow"}`],
    ['Stop showing this kind', '{"key":"kind:due","mode":"forever"}'],
  ])('sends the right mute and moves on: %s', async (name, body) => {
    todayReads = [
      { status: 200, notice: FIRST },
      { status: 200, notice: NEXT },
    ]
    renderLine()
    await region()
    fireEvent.click(button(name))
    expect(await screen.findByText(NEXT_TEXT)).toBeInTheDocument()
    expect(screen.queryByText(FIRST_TEXT)).toBeNull()
    expect(posts).toEqual([body])
    expect(todayCount).toBe(2)
  })

  // [F1224-486]
  it('one click, one request', async () => {
    serve(FIRST)
    renderLine()
    await region()
    const ack = button('Got it')
    // one act: no redraw between the clicks, so a disabled button cannot help
    act(() => {
      ack.click()
      ack.click()
    })
    await waitFor(() => expect(todayCount).toBe(2))
    expect(posts).toHaveLength(1)
  })

  // [F1224-486]
  it('stays disabled until today has been read again', async () => {
    let release = () => {}
    holdReread = new Promise((resolve) => {
      release = resolve
    })
    todayReads = [
      { status: 200, notice: FIRST },
      { status: 200, notice: NEXT },
    ]
    renderLine()
    await region()
    fireEvent.click(button('Got it'))
    await waitFor(() => expect(todayCount).toBe(2))
    await act(() => new Promise((r) => setTimeout(r, 30)))
    for (const name of ['Got it', 'Remind me tomorrow', 'Stop showing this kind']) {
      expect(button(name)).toBeDisabled()
    }
    fireEvent.click(button('Stop showing this kind'))
    expect(posts).toHaveLength(1)
    release()
    expect(await screen.findByText(NEXT_TEXT)).toBeInTheDocument()
    expect(button('Got it')).toBeEnabled()
  })

  // [F1224-486]
  it('keeps line on failure', async () => {
    postStatus = 500
    serve(FIRST)
    renderLine()
    await region()
    fireEvent.click(button('Got it'))
    expect(await screen.findByRole('alert')).toHaveTextContent('That was not saved. Please try again.')
    expect(screen.getByText(FIRST_TEXT)).toBeInTheDocument()
    await waitFor(() => expect(button('Got it')).toBeEnabled())
    fireEvent.click(button('Got it'))
    await waitFor(() => expect(posts).toHaveLength(2))

    // the next item starts without the failure line
    serve(NEXT)
    await act(() => client.invalidateQueries({ queryKey: ['presence', 'today'] }))
    expect(await screen.findByText(NEXT_TEXT)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })
})

describe('NoticeLine absence', () => {
  // [F1224-487]
  it('renders nothing without a notice', async () => {
    const unreadable: unknown[] = [
      undefined,
      null,
      { key: 'x', kind: 'other', title: 'T', count: 1 },
      { ...due('today', 0), key: '' },
      due('later', 0),
      { key: 'proposals_waiting:2026-52', kind: 'proposals_waiting', count: 0 },
    ]
    for (const notice of unreadable) {
      todayCount = 0
      serve(notice)
      const view = renderLine()
      await waitFor(() => expect(client.getQueryData(['presence', 'today'])).toBeDefined())
      await act(() => new Promise((r) => setTimeout(r, 0)))
      expect(view.container).toBeEmptyDOMElement()
      view.unmount()
    }

    // a later read that fails takes the line away
    todayCount = 0
    todayReads = [{ status: 200, notice: FIRST }, { status: 500 }]
    const view = renderLine()
    await region()
    await act(() => client.invalidateQueries({ queryKey: ['presence', 'today'] }))
    await waitFor(() => expect(view.container).toBeEmptyDOMElement())
  })
})

// [F1224-745] The pressed button goes with its notice, or is disabled for a while.
describe('NoticeLine focus', () => {
  /** What a browser does when the focused button is disabled; jsdom does not. */
  const dropFocus = () => {
    const passing = document.createElement('button')
    document.body.append(passing)
    passing.focus()
    passing.remove()
  }

  function renderPage() {
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    return render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <h1 id="presence-heading" tabIndex={-1}>
            Presence
          </h1>
          <input aria-label="elsewhere" />
          <NoticeLine />
        </MemoryRouter>
      </QueryClientProvider>,
    )
  }

  /** Presses the second button with the next read of today held back. */
  async function press(next: unknown, moveTo?: () => HTMLElement) {
    let release = () => {}
    holdPost = new Promise((resolve) => (release = resolve))
    holdReread = null
    todayCount = 0
    todayReads = [
      { status: 200, notice: FIRST },
      { status: 200, notice: next },
    ]
    const view = renderPage()
    await region()
    button('Remind me tomorrow').focus()
    fireEvent.click(button('Remind me tomorrow'))
    await waitFor(() => expect(button('Got it')).toBeDisabled())
    dropFocus()
    expect(document.activeElement).toBe(document.body)
    moveTo?.().focus()
    release()
    return view
  }

  it('the focus moves on after a button', async () => {
    const toNext = await press(NEXT)
    await screen.findByText(NEXT_TEXT)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('region')))
    toNext.unmount()

    const toHeading = await press(undefined)
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading')))
    toHeading.unmount()

    // still the same notice after the read: back to the button pressed
    const same = await press(FIRST)
    await waitFor(() => expect(button('Got it')).toBeEnabled())
    expect(document.activeElement).toBe(button('Remind me tomorrow'))
    same.unmount()

    postStatus = 500
    const failed = await press(FIRST)
    await screen.findByRole('alert')
    await waitFor(() => expect(document.activeElement).toBe(button('Remind me tomorrow')))
    failed.unmount()

    postStatus = 204
    const movedAway = await press(NEXT, () => screen.getByRole('textbox'))
    await screen.findByText(NEXT_TEXT)
    await act(() => new Promise((r) => setTimeout(r, 50)))
    expect(document.activeElement).toBe(screen.getByRole('textbox'))
    movedAway.unmount()
  })
})
