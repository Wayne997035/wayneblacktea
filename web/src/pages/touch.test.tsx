// [F1224-772] On a phone every control is at least 44 px high. jsdom has no layout, so
// this looks for the class that makes it so; the real sizes were measured in a browser.
import type { ReactElement } from 'react'
import { afterEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { CalendarControls } from '../components/calendar/CalendarControls'
import { DayDrawer } from '../components/calendar/DayDrawer'
import { UpcomingNearTermCard } from '../components/dashboard/UpcomingNearTermCard'
import { UpcomingTasksCard } from '../components/dashboard/UpcomingTasksCard'
import { DecisionEntry } from '../components/decisions/DecisionEntry'
import { ProjectModal } from '../components/projects/ProjectModal'
import { CalendarPage } from './CalendarPage'
import { LearningHistoryPage } from './LearningHistoryPage'
import { ProjectDetailPage } from './ProjectDetailPage'
import { WorkspacePage } from './WorkspacePage'

const AT = '2026-05-01T00:00:00Z'
const TASK = { id: 't1', title: 'Row', status: 'pending', priority: 3, due_date: AT }
const DECISION = { id: 'd1', title: 'Row', context: 'c', decision: 'd', rationale: 'r', alternatives: null, repo_name: null, created_at: AT }

// Everything else answers 500; the pages keep their own controls then.
const ANSWERS: Record<string, unknown> = {
  '/api/dashboard/upcoming': [TASK],
  '/api/dashboard/upcoming-tasks': {
    groups: { today: [TASK], tomorrow: [], day_after: [], upcoming: [], unscheduled_important: [] },
  },
  '/api/timeline': { events: [{ kind: 'decision', occurred_at: AT, ref_id: 'e1', title: 'Row', repo_name: 'repo' }] },
}

afterEach(() => {
  vi.unstubAllGlobals()
})

const nothing = () => {}

function show(ui: ReactElement) {
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string) => {
      const path = url.split('?')[0]
      return Promise.resolve(
        path in ANSWERS ? new Response(JSON.stringify(ANSWERS[path])) : new Response('{"error":"boom"}', { status: 500 }),
      )
    }),
  )
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
}

it.each<[string, ReactElement, string]>([
  [
    'calendar bar',
    <CalendarControls
      selectedDate={new Date(2026, 11, 26)}
      view="month"
      kindFilter={new Set()}
      onDateChange={nothing}
      onViewChange={nothing}
      onToggleKind={nothing}
    />,
    'button, input',
  ],
  ['calendar repo filter', <CalendarPage />, 'select'],
  // [F1224-782]
  ['calendar day', <DayDrawer day={new Date(2026, 11, 26)} events={[]} kindFilter={new Set()} onClose={nothing} />, 'button'],
  ['project priority', <ProjectModal goals={[]} onClose={nothing} />, '[role=radio]'],
  ['near-term tasks', <UpcomingNearTermCard />, 'a'],
  ['upcoming tasks', <UpcomingTasksCard />, 'a[href*="task_id"]'],
  ['a decision', <DecisionEntry decision={DECISION} />, 'button'],
  ['learning history filters', <LearningHistoryPage />, '[role=tab]'],
  ['workspace', <WorkspacePage />, 'select, button'],
  ['project, back', <ProjectDetailPage />, 'button'],
])('%s: 44 px high on a phone', async (_name, ui, controls) => {
  const { container } = show(ui)
  await vi.waitFor(() => expect(container.querySelector(controls)).not.toBeNull())
  const small = [...container.querySelectorAll<HTMLElement>(controls)].filter(
    (el) => !((el instanceof HTMLInputElement && el.type === 'checkbox' ? el.closest('label') : el)?.classList.contains('min-h-11')),
  )
  expect(small.map((el) => el.getAttribute('aria-label') ?? el.textContent)).toEqual([])
})

it('clear calendar filter: 44 px high on a phone', async () => { // [F1224-782]
  show(<CalendarPage />)
  const filter = await screen.findByRole('combobox')
  await screen.findByRole('option', { name: 'repo' })
  fireEvent.change(filter, { target: { value: 'repo' } })
  expect(screen.getByRole('button', { name: 'Clear repo filter' })).toHaveClass('min-h-11')
})

it('the way back from a project that failed to load says back, not cancel', async () => {
  vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('{"error":"boom"}', { status: 500 }))))
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <ProjectDetailPage />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  expect(await screen.findByRole('button', { name: 'Back' })).toBeInTheDocument()
})
