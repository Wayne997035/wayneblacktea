// [F1224-770] The blocks F1224-760 left out: they said the read failed, but gave no way
// to try again and dropped what was already on screen. Real hooks over a fake fetch.
import type { ReactElement } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { AiCostCard } from '../components/dashboard/AiCostCard'
import { RecentAutomationFeedCard } from '../components/dashboard/RecentAutomationFeedCard'
import { LearningHistoryPage } from './LearningHistoryPage'
import en from '../i18n/en.json'

const STATS = { total_reviews: 9, reviews_7d: 2, mastered: 1, total_concepts: 4, streak_days: 7 }
const HISTORY = [
  { id: 'c1', title: 'History row', status: 'reviewing', tags: [], review_count: 1, last_reviewed_at: null, first_reviewed_at: null, next_review_at: null },
]

/** What each path answers; a path that is missing answers 500. */
let answers: Record<string, unknown>
let calls: string[]

beforeEach(() => {
  calls = []
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string) => {
      const path = url.split('?')[0]
      calls.push(path)
      return Promise.resolve(
        path in answers ? new Response(JSON.stringify(answers[path])) : new Response('{"error":"boom"}', { status: 500 }),
      )
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
})

const cases: { name: string; ui: ReactElement; path: string; data: unknown; row: string; others: Record<string, unknown> }[] = [
  {
    name: 'AI cost',
    ui: <AiCostCard />,
    path: '/api/dashboard/ai-cost',
    data: { by_model: [{ model: 'cost-row', total_cost_usd: 1, input_tokens: 1, output_tokens: 1 }], total_cost_usd: 1, period: '30d' },
    row: 'cost-row',
    others: {},
  },
  {
    name: 'automation feed',
    ui: <RecentAutomationFeedCard />,
    path: '/api/dashboard/automation-feed',
    data: { feed: [{ id: 'f1', action: 'feed-row', kind: 'activity', occurred_at: '2026-05-01T00:00:00Z' }], fetched_at: '2026-05-01T00:00:00Z' },
    row: 'feed-row',
    others: {},
  },
  { name: 'learning history', ui: <LearningHistoryPage />, path: '/api/learning/history', data: HISTORY, row: 'History row', others: { '/api/learning/stats': STATS } },
  { name: 'learning stats', ui: <LearningHistoryPage />, path: '/api/learning/stats', data: STATS, row: '7d', others: { '/api/learning/history': HISTORY } },
]

function show(ui: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

const count = (path: string) => calls.filter((c) => c === path).length

describe('a failed read is not an empty block', () => {
  it.each(cases)('says so and tries its own read again: $name', async ({ ui, path, data, row, others }) => {
    answers = { ...others }
    show(ui)
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(en.error.loadFailed)
    // The heatmap and the numbers are drawn from the same reads.
    if (path === '/api/learning/history') expect(screen.queryByRole('grid')).toBeNull()
    if (path === '/api/learning/stats') expect(screen.queryByText(en.learningHistory.statsTotal)).toBeNull()

    answers = { ...others, [path]: data }
    const before = { ...Object.fromEntries(Object.keys(others).map((p) => [p, count(p)])), [path]: count(path) + 1 }
    await userEvent.click(within(alert).getByRole('button', { name: en.common.retry }))
    expect(await screen.findByText(row)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
    for (const [p, n] of Object.entries(before)) expect([p, count(p)]).toEqual([p, n])
  })

  it.each(cases)('keeps what was already read: $name', async ({ ui, path, data, row, others }) => {
    answers = { ...others, [path]: data }
    const client = show(ui)
    expect(await screen.findByText(row)).toBeInTheDocument()

    answers = { ...others }
    await act(() => client.refetchQueries())
    await waitFor(() => expect(client.getQueryCache().findAll().some((q) => q.state.status === 'error')).toBe(true))
    // The query tells the screen a tick later; assert on what is drawn after that.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
    expect(screen.getByText(row)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
