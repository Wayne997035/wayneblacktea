// [F1224-640] The project filter and the list under it always agree.
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { TaskList } from './TaskList'
import type { Project, Task } from '../../types/api'

const api = vi.hoisted(() => vi.fn())
vi.mock('../../lib/api', () => ({ apiFetch: api }))

beforeEach(() => {
  api.mockReset()
  api.mockImplementation((path: string) => Promise.resolve(path === '/api/tasks' ? [otherTask] : []))
})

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

// [F1224-760] A read that failed is not a list with nothing in it.
describe('TaskList when a read fails', () => {
  // [F1224-760]
  it.each([
    { list: 'all projects', pick: null, path: '/api/tasks' },
    { list: 'one project', pick: 'q', path: '/api/projects/q/tasks' },
  ])('a failed read is not an empty list: $list', async ({ pick, path }) => {
    let failing = true
    api.mockImplementation((url: string) => {
      if (url !== path) return Promise.resolve([])
      return failing ? Promise.reject(new Error('500: boom')) : Promise.resolve([otherTask])
    })
    const reads = () => api.mock.calls.filter(([url]) => url === path).length
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={client}>
        <TaskList projects={[other]} />
      </QueryClientProvider>,
    )
    if (pick) await user.selectOptions(screen.getByRole('combobox'), pick)

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load')
    expect(screen.queryByText('No tasks')).toBeNull()
    const before = reads()
    failing = false
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('Task from Q')).toBeInTheDocument()
    expect(reads()).toBe(before + 1)

    // What was already read stays on screen when a later read fails.
    failing = true
    await act(() => client.refetchQueries())
    // The query tells the screen a tick later; assert on what is drawn after that.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
    expect(client.getQueryCache().getAll().some((q) => q.state.status === 'error')).toBe(true)
    expect(screen.getByText('Task from Q')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
