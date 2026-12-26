// [F1224-760] A read that failed is not an empty dashboard. The real hooks run over a
// fake fetch, so a hook that swallowed an error would show up here.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { DashboardPage } from './DashboardPage'
import en from '../i18n/en.json'

const AT = '2026-05-01T00:00:00Z'

const EMPTY: Record<string, unknown> = {
  '/api/context/today': {
    goals: [],
    projects: [],
    weekly_progress: { completed: 0, total: 0 },
    pending_handoff: null,
  },
  '/api/dashboard/next-task': { task: null },
  '/api/dashboard/upcoming-tasks': {
    groups: { today: [], tomorrow: [], day_after: [], upcoming: [], unscheduled_important: [] },
  },
  '/api/dashboard/upcoming': [],
  '/api/dashboard/recent-decisions': [],
  '/api/proposals/pending': [],
  '/api/learning/reviews': [],
  '/api/knowledge': [],
  '/api/dashboard/automation-feed': { feed: [], fetched_at: AT },
  '/api/dashboard/ai-cost': { by_model: [], total_cost_usd: 0, period: '30d' },
}

const FILLED: Record<string, unknown> = {
  '/api/context/today': {
    goals: [],
    projects: [
      { id: 'p1', name: 'demo', title: 'Active project', status: 'active', area: 'eng', priority: 3, created_at: AT, updated_at: AT },
    ],
    weekly_progress: { completed: 1, total: 2 },
    pending_handoff: { id: 'h1', intent: 'Handoff intent', created_at: AT },
  },
  '/api/dashboard/next-task': { task: { id: 't1', title: 'Next task row', priority: 1, status: 'pending' } },
  '/api/dashboard/upcoming-tasks': {
    groups: {
      today: [{ id: 't2', title: 'Upcoming row', status: 'pending', priority: 3 }],
      tomorrow: [],
      day_after: [],
      upcoming: [],
      unscheduled_important: [],
    },
  },
  '/api/dashboard/upcoming': [{ id: 't3', title: 'Near term row', due_date: AT, status: 'pending', priority: 3 }],
  '/api/dashboard/recent-decisions': [
    { id: 'd1', title: 'Decision row', context: '', decision: '', rationale: '', created_at: AT },
  ],
  '/api/proposals/pending': [
    { id: 'pr1', type: 'task', status: 'pending', payload: {}, proposed_by: null, created_at: AT, resolved_at: null },
  ],
  '/api/learning/reviews': [
    { concept_id: 'c1', schedule_id: 's1', title: 'Review row', content: '', stability: 1, difficulty: 1, due_date: AT, review_count: 0 },
  ],
  '/api/knowledge': [
    { id: 'k1', type: 'til', title: 'Knowledge row', content: '', url: null, tags: [], created_at: AT, updated_at: AT, source: 'manual', learning_value: null },
  ],
  '/api/dashboard/automation-feed': { feed: [{ id: 'f1', action: 'Feed row', kind: 'activity', occurred_at: AT }], fetched_at: AT },
  '/api/dashboard/ai-cost': {
    by_model: [{ model: 'Cost row', total_cost_usd: 1, input_tokens: 1, output_tokens: 1 }],
    total_cost_usd: 1,
    period: '30d',
  },
}

// Where each card sits on the page, and the one endpoint it reads.
const CARDS = [
  { title: en.dashboard.sections.nextTask, path: '/api/dashboard/next-task', row: 'Next task row' },
  { title: en.dashboard.sections.upcomingTasks, path: '/api/dashboard/upcoming-tasks', row: 'Upcoming row' },
  { title: en.dashboard.widgets.nearTermTasks, path: '/api/dashboard/upcoming', row: 'Near term row' },
  { title: en.dashboard.widgets.recentDecisions, path: '/api/dashboard/recent-decisions', row: 'Decision row' },
  { title: en.dashboard.widgets.pendingProposals, path: '/api/proposals/pending', row: en.dashboard.widgets.pendingProposals },
  { title: en.dashboard.widgets.dueReviews, path: '/api/learning/reviews', row: 'Review row' },
  { title: en.dashboard.widgets.recentKnowledge, path: '/api/knowledge', row: 'Knowledge row' },
  { title: en.dashboard.automationFeed, path: '/api/dashboard/automation-feed', row: 'Feed row' },
  { title: en.dashboard.aiCost.title, path: '/api/dashboard/ai-cost', row: 'Cost row' },
]

const BLANKS = [
  en.dashboard.noNextTask,
  en.dashboard.noUpcomingTasks,
  en.dashboard.noNearTermTasks,
  en.dashboard.noProjects,
  en.dashboard.noTasksThisWeek,
  en.dashboard.noHandoff,
  en.proposals.allCaughtUp,
  en.decisions.noDecisions,
  en.knowledge.noItems,
  en.reviews.noDue,
  en.dashboard.noMcpActions,
  en.dashboard.aiCost.empty,
]

const PAGE_SECTIONS = [
  en.dashboard.sections.activeProjects,
  en.dashboard.sections.weeklyProgress,
  en.dashboard.sections.nextSession,
]

// null = the server answers 500 for that path.
let answer: (path: string) => unknown
let calls: string[]

beforeEach(() => {
  calls = []
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string) => {
      const path = url.split('?')[0]
      calls.push(path)
      // The ping retries after a second whatever the client says; it is not under test.
      const body = path === '/health' ? {} : answer(path)
      return Promise.resolve(
        body === null
          ? new Response('boom', { status: 500 })
          : new Response(JSON.stringify(body), { status: 200 }),
      )
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
})

const count = (path: string) => calls.filter((c) => c === path).length

function renderPage() {
  // no retry keeps a failure quick
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DashboardPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return client
}

const card = (title: string) => within(screen.getAllByText(title)[0].closest('section')!)
const settle = (client: QueryClient) => waitFor(() => expect(client.isFetching()).toBe(0))

describe('DashboardPage when a read fails', () => {
  // [F1224-760]
  it('a failed read is not an empty dashboard: every card says so and retries its own read', async () => {
    answer = (path) => (path === '/api/context/today' ? EMPTY[path] : null)
    const client = renderPage()
    await settle(client)
    const user = userEvent.setup()

    for (const blank of BLANKS.filter(
      (b) => b !== en.dashboard.noProjects && b !== en.dashboard.noTasksThisWeek && b !== en.dashboard.noHandoff,
    )) {
      expect(screen.queryByText(blank)).toBeNull()
    }
    for (const { title, path } of CARDS) {
      expect(card(title).getByRole('alert')).toHaveTextContent('Failed to load')
      const before = count(path)
      await user.click(card(title).getByRole('button', { name: 'Retry' }))
      await settle(client)
      expect([path, count(path)]).toEqual([path, before + 1])
    }
  })

  // [F1224-760]
  it('a failed read is not an empty dashboard: the sections fed by today go away, with their titles', async () => {
    answer = (path) => (path === '/api/context/today' ? null : (EMPTY[path] ?? null))
    const client = renderPage()
    await settle(client)
    const user = userEvent.setup()

    for (const title of PAGE_SECTIONS) expect(screen.queryByText(title)).toBeNull()
    for (const blank of [en.dashboard.noProjects, en.dashboard.noTasksThisWeek, en.dashboard.noHandoff]) {
      expect(screen.queryByText(blank)).toBeNull()
    }
    const banner = screen.getAllByRole('alert')[0]
    const before = count('/api/context/today')
    await user.click(within(banner).getByRole('button', { name: 'Retry' }))
    await settle(client)
    expect(count('/api/context/today')).toBe(before + 1)
  })

  // [F1224-760]
  it('a failed read is not an empty dashboard: what was already read stays', async () => {
    answer = (path) => FILLED[path] ?? null
    const client = renderPage()
    await settle(client)
    const rows = () => {
      for (const { title, row } of CARDS) expect(card(title).getAllByText(row).length).toBeGreaterThan(0)
      expect(screen.getByText('Active project')).toBeInTheDocument()
      expect(screen.getByText('Handoff intent')).toBeInTheDocument()
      for (const title of PAGE_SECTIONS) expect(screen.getAllByText(title).length).toBeGreaterThan(0)
    }
    rows()

    answer = () => null
    await act(() => client.refetchQueries())
    await settle(client)

    for (const { path } of CARDS) expect(count(path)).toBeGreaterThan(1)
    rows()
    for (const { title } of CARDS) expect(card(title).queryByRole('alert')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull()
  })

  // [F1224-760] Control: with nothing there, the blank sentences do appear.
  it('a failed read is not an empty dashboard: an empty answer still says empty', async () => {
    answer = (path) => EMPTY[path] ?? null
    const client = renderPage()
    await settle(client)

    for (const blank of BLANKS) expect(screen.getByText(blank)).toBeInTheDocument()
  })
})
