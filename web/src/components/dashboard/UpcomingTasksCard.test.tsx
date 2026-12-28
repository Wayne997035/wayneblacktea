import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { UpcomingTasksCard } from './UpcomingTasksCard'
import { useDashboardUpcomingTasks } from '../../hooks/useDashboardUpcomingTasks'

vi.mock('../../hooks/useDashboardUpcomingTasks', () => ({
  useDashboardUpcomingTasks: vi.fn(),
}))

function renderDue(due: string) {
  vi.mocked(useDashboardUpcomingTasks).mockReturnValue({
    data: { groups: { upcoming: [{ id: 't1', title: 'Ship it', due_date: due }] } },
    isLoading: false,
  } as unknown as ReturnType<typeof useDashboardUpcomingTasks>)
  render(
    <MemoryRouter>
      <UpcomingTasksCard />
    </MemoryRouter>,
  )
}

// [F1224-342]
describe('UpcomingTasksCard due date west of Taipei', () => {
  beforeEach(() => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    expect(new Date('2026-12-24T00:00:00Z').getTimezoneOffset()).toBe(480)
  })

  afterEach(() => {
    vi.unstubAllEnvs()
  })

  // [F1224-342]
  it.each([
    ['2026-12-24T00:00:00Z', 'Dec 24'],
    ['2026-12-24T17:00:00Z', 'Dec 25'],
  ])('shows %s as %s', (due, shown) => {
    renderDue(due)
    expect(screen.getByText(shown)).toBeInTheDocument()
  })
})
