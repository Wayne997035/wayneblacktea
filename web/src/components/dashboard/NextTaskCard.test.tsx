import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { NextTaskCard } from './NextTaskCard'
import { useDashboardNextTask } from '../../hooks/useDashboardNextTask'

vi.mock('../../hooks/useDashboardNextTask', () => ({
  useDashboardNextTask: vi.fn(),
}))

function renderDue(due: string) {
  vi.mocked(useDashboardNextTask).mockReturnValue({
    data: { task: { id: 't1', title: 'Ship it', priority: 1, due_date: due } },
    isLoading: false,
  } as unknown as ReturnType<typeof useDashboardNextTask>)
  render(<NextTaskCard onNavigate={() => {}} />)
}

// [F1224-342]
describe('NextTaskCard due date west of Taipei', () => {
  beforeEach(() => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    expect(new Date('2026-12-24T00:00:00Z').getTimezoneOffset()).toBe(480)
  })

  afterEach(() => {
    vi.unstubAllEnvs()
  })

  // [F1224-342]
  it.each([
    ['2026-12-24T00:00:00Z', 'Due: Dec 24'],
    ['2026-12-24T17:00:00Z', 'Due: Dec 25'],
  ])('shows %s as %s', (due, shown) => {
    renderDue(due)
    expect(screen.getByText(shown)).toBeInTheDocument()
  })
})
