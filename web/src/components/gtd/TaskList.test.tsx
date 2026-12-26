// [F1224-640] The project filter and the list under it always agree.
import { describe, it, expect, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { TaskList } from './TaskList'
import type { Project, Task } from '../../types/api'

vi.mock('../../lib/api', () => ({
  apiFetch: (path: string) => Promise.resolve(path === '/api/tasks' ? [otherTask] : []),
}))

function makeProject(id: string, title: string): Project {
  return {
    id,
    name: id,
    title,
    status: 'active',
    area: 'engineering',
    priority: 3,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  }
}

const chosen = makeProject('p', 'Project P')
const other = makeProject('q', 'Project Q')

const otherTask: Task = {
  id: 't1',
  project_id: 'q',
  title: 'Task from Q',
  status: 'pending',
  area: 'engineering',
  priority: 3,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

describe('TaskList project filter', () => {
  // [F1224-640]
  it('falls back to all projects when the chosen one is gone', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const view = (projects: Project[]) => (
      <QueryClientProvider client={client}>
        <TaskList projects={projects} />
      </QueryClientProvider>
    )
    const user = userEvent.setup()
    const { rerender } = render(view([chosen, other]))
    const select = screen.getByRole('combobox')

    await user.selectOptions(select, 'p')
    expect(await screen.findByText('No tasks')).toBeInTheDocument()

    // Control: while P still exists the choice is kept.
    rerender(view([chosen]))
    expect(select).toHaveValue('p')
    expect(screen.getByText('No tasks')).toBeInTheDocument()

    rerender(view([other]))
    expect(select).toHaveValue('all')
    expect(await screen.findByText('Task from Q')).toBeInTheDocument()
  })
})
