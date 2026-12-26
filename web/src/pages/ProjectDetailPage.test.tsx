import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Routes, Route } from 'react-router-dom'
import { ProjectDetailPage } from './ProjectDetailPage'
import type { Project, Task, TaskStatus } from '../types/api'

// useTasks: capture the (projectId, statusFilter) call signature so we can
// verify the page asks for ?status=all (the bug was that it only asked for
// active tasks, hiding the entire completed section).
const useTasksByProjectMock = vi.fn()
const useCompleteTaskMock = vi.fn()

vi.mock('../hooks/useTasks', () => ({
  useTasksByProject: (projectId: string, statusFilter: 'active' | 'all' = 'active') =>
    useTasksByProjectMock(projectId, statusFilter),
  useCompleteTask: (projectId?: string) => useCompleteTaskMock(projectId),
  useDeleteTask: () => ({ mutateAsync: vi.fn(), isPending: false }),
}))

const useProjectMock = vi.fn()
vi.mock('../hooks/useProjects', async (importOriginal) => ({
  useDeleteProject: (await importOriginal<Record<string, unknown>>()).useDeleteProject,
  useProject: (id: string) => useProjectMock(id),
  useCreateProject: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useUpdateProject: () => ({ mutateAsync: vi.fn(), isPending: false }),
}))

const useDecisionsMock = vi.fn()
vi.mock('../hooks/useDecisions', async (importOriginal) => ({
  ...(await importOriginal<Record<string, unknown>>()),
  useDecisions: (projectId: string, opts?: { enabled?: boolean }) =>
    useDecisionsMock(projectId, opts),
}))

const sampleProject: Project = {
  id: 'p1',
  name: 'demo',
  title: 'Demo Project',
  status: 'active',
  area: 'engineering',
  priority: 3,
  created_at: '2026-04-01T00:00:00Z',
  updated_at: '2026-05-01T00:00:00Z',
}

function makeTask(overrides: Partial<Task>): Task {
  return {
    id: 't?',
    title: 'a task',
    status: 'pending' as TaskStatus,
    area: 'unsorted', // [F0925-23]
    priority: 3,
    created_at: '2026-04-01T00:00:00Z',
    updated_at: '2026-05-01T00:00:00Z',
    ...overrides,
  }
}

function renderPage(projectId = 'p1') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[`/projects/${projectId}`]}>
        <Routes>
          <Route path="/projects/:id" element={<ProjectDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

beforeEach(() => {
  useTasksByProjectMock.mockReset()
  useCompleteTaskMock.mockReset()
  useProjectMock.mockReset()
  useDecisionsMock.mockReset()

  useProjectMock.mockReturnValue({ data: sampleProject, isLoading: false, isError: false })
  useDecisionsMock.mockReturnValue({ data: [], isLoading: false, isError: false })
  useCompleteTaskMock.mockReturnValue({ mutateAsync: vi.fn() })
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('ProjectDetailPage', () => {
  it('requests tasks with statusFilter="all" so completed rows are reachable', () => {
    useTasksByProjectMock.mockReturnValue({ data: [], isLoading: false })

    renderPage('p1')

    expect(useTasksByProjectMock).toHaveBeenCalledWith('p1', 'all')
  })

  it('renders the COMPLETED section with task title and timestamp when API returns done tasks', () => {
    const open = makeTask({ id: 't-open', title: 'open work', status: 'pending' })
    const done = makeTask({
      id: 't-done',
      title: 'shipped work',
      status: 'completed',
      updated_at: '2026-05-07T13:30:00Z',
    })
    useTasksByProjectMock.mockReturnValue({ data: [open, done], isLoading: false })

    renderPage()

    // Section header — the bug pre-fix: section was rendered but was always empty.
    expect(screen.getByText('COMPLETED')).toBeInTheDocument()
    // Count chip — exactly 1 done task in fixture.
    expect(screen.getByText('1 done')).toBeInTheDocument()
    // Completed task body — was previously filtered out by the backend.
    expect(screen.getByText('shipped work')).toBeInTheDocument()
    // Timestamp footer — sourced from updated_at; verify the raw value is
    // surfaced via data-completed-at so the rendered text doesn't lock the
    // assertion to a specific locale formatter.
    const footer = screen.getByTestId('completed-at')
    expect(footer).toHaveAttribute('data-completed-at', '2026-05-07T13:30:00Z')

    // The completed task MUST NOT also appear in the open list, and the
    // open task MUST NOT appear under "completed". Sanity check by looking
    // at the dedicated lists.
    const openList = screen.getByLabelText('Project open tasks')
    expect(openList).toHaveTextContent('open work')
    expect(openList).not.toHaveTextContent('shipped work')

    const doneList = screen.getByLabelText('Project completed tasks')
    expect(doneList).toHaveTextContent('shipped work')
    expect(doneList).not.toHaveTextContent('open work')
  })

  it('hides the COMPLETED section entirely when the project has no done tasks', () => {
    const open = makeTask({ id: 't-open', title: 'still going', status: 'pending' })
    useTasksByProjectMock.mockReturnValue({ data: [open], isLoading: false })

    renderPage()

    expect(screen.queryByText('COMPLETED')).toBeNull()
    expect(screen.queryByLabelText('Project completed tasks')).toBeNull()
    // Open list still rendered — guards against the new structure regressing
    // the empty-completed case to "no tasks at all".
    expect(screen.getByLabelText('Project open tasks')).toHaveTextContent('still going')
  })

  it('shows "no tasks yet" copy when API returns an empty list (neither section rendered)', () => {
    useTasksByProjectMock.mockReturnValue({ data: [], isLoading: false })

    renderPage()

    expect(screen.getByText('No tasks yet')).toBeInTheDocument()
    expect(screen.queryByText('COMPLETED')).toBeNull()
    expect(screen.queryByLabelText('Project open tasks')).toBeNull()
    expect(screen.queryByLabelText('Project completed tasks')).toBeNull()
  })
})

// [F1224-760] A read that failed is not a list with nothing in it.
describe('ProjectDetailPage when a read fails', () => {
  const failed = (refetch: () => void, data?: unknown) => ({ data, isLoading: false, isError: true, refetch })
  const openCount = /\d+ open/

  beforeEach(() => {
    useTasksByProjectMock.mockReturnValue({ data: [], isLoading: false, isError: false })
  })

  // [F1224-760]
  it('a failed read is not an empty list: tasks', async () => {
    const refetch = vi.fn()
    useTasksByProjectMock.mockReturnValue(failed(refetch))
    const user = userEvent.setup()
    const first = renderPage()

    expect(screen.getByRole('alert')).toHaveTextContent('Failed to load')
    expect(screen.queryByText('No tasks yet')).toBeNull()
    expect(screen.queryByText(openCount)).toBeNull()
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalledTimes(1)
    first.unmount()

    useTasksByProjectMock.mockReturnValue(failed(refetch, [makeTask({ title: 'read earlier' })]))
    renderPage()
    expect(screen.getByText('read earlier')).toBeInTheDocument()
    expect(screen.getByText(openCount)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  // [F1224-760]
  it('a failed read is not an empty list: decisions', async () => {
    const refetch = vi.fn()
    useDecisionsMock.mockReturnValue(failed(refetch))
    const user = userEvent.setup()
    const first = renderPage()

    expect(screen.getByRole('alert')).toHaveTextContent('Failed to load')
    expect(screen.queryByText('No decisions recorded')).toBeNull()
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalledTimes(1)
    first.unmount()

    const decision = {
      id: 'd1', title: 'read earlier', context: '', decision: '', rationale: '', created_at: '2026-05-01T00:00:00Z',
    }
    useDecisionsMock.mockReturnValue(failed(refetch, [decision]))
    renderPage()
    expect(screen.getByText('read earlier')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  // [F1224-760]
  it('a failed read is not an empty list: the project itself', async () => {
    const refetch = vi.fn()
    useProjectMock.mockReturnValue(failed(refetch))
    const user = userEvent.setup()
    const first = renderPage()

    expect(screen.getByRole('alert')).toHaveTextContent('Failed to load')
    expect(screen.getByText('Back')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalledTimes(1)
    first.unmount()

    useProjectMock.mockReturnValue(failed(refetch, sampleProject))
    renderPage()
    expect(screen.getByRole('heading', { name: 'Demo Project' })).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })
})

describe('ProjectDetailPage delete', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  // [F1224-167]
  it('returns to list after delete', async () => {
    const calls: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string, init?: RequestInit) => {
        const method = init?.method ?? 'GET'
        calls.push(`${method} ${url}`)
        if (method === 'DELETE') return Promise.resolve(new Response('{"deleted":true}', { status: 200 }))
        const body = url.endsWith('/api/projects/p1') ? JSON.stringify(sampleProject) : '[]'
        return Promise.resolve(new Response(body, { status: 200 }))
      }),
    )
    const actual = await vi.importActual<typeof import('../hooks/useProjects')>('../hooks/useProjects')
    useProjectMock.mockImplementation(actual.useProject)
    // Real decisions query too, so its invalidation re-renders the page as in the app.
    const decisions = await vi.importActual<typeof import('../hooks/useDecisions')>('../hooks/useDecisions')
    useDecisionsMock.mockImplementation(decisions.useDecisions)
    const tasks = await vi.importActual<typeof import('../hooks/useTasks')>('../hooks/useTasks')
    useTasksByProjectMock.mockImplementation(tasks.useTasksByProject)
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/projects/p1']}>
          <Routes>
            <Route path="/projects/:id" element={<ProjectDetailPage />} />
            <Route path="/gtd" element={<p>gtd list</p>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    )

    await user.click(await screen.findByRole('button', { name: 'Edit project' }))
    await user.click(screen.getByRole('button', { name: 'Delete project' }))

    expect(await screen.findByText('gtd list')).toBeInTheDocument()
    await waitFor(() => expect(client.isFetching()).toBe(0))
    const sent = calls.indexOf('DELETE /api/projects/p1')
    expect(calls.slice(0, sent)).toContain('GET /api/projects/p1')
    // Neither the project nor its tasks: both are 404 once it is deleted.
    expect(calls.slice(sent + 1).filter((c) => c.includes('/api/projects/p1'))).toEqual([])
  })
})
