/**
 * Mutation-testable proof for the GtdPage consumption-point fix: the goal
 * progress card (GoalCard) undercounted completed tasks because
 * projectsQuery only asked for active projects, so a completed project's
 * tasks had no `project_id -> goal_id` mapping and silently dropped out of
 * `goalTaskCounts` (see GtdPage.tsx, GoalCard.tsx).
 *
 * `useProjectsMock` below faithfully mirrors the real backend contract
 * (status unset => active-only, status='all' => everything) documented in
 * internal/handler/gtd_handler.go's ListProjects. That means this test is
 * mutation-sensitive on its own: if GtdPage.tsx regresses `useProjects('all')`
 * back to `useProjects()`, the mock starts returning only the active project,
 * `p-done`'s tasks lose their goal mapping, and the assertion on the
 * rendered "3 / 5" count fails.
 */
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { GtdPage } from './GtdPage'
import type { Goal, Project, Task } from '../types/api'

const useGoalsMock = vi.fn()
const mutation = () => ({ mutateAsync: vi.fn().mockResolvedValue({}), isPending: false })
vi.mock('../hooks/useGoals', () => ({
  useGoals: () => useGoalsMock(),
  useCreateGoal: () => mutation(),
  useUpdateGoal: () => mutation(),
  useDeleteGoal: () => mutation(),
}))

const useProjectsMock = vi.fn()
vi.mock('../hooks/useProjects', () => ({
  useProjects: (status?: string) => useProjectsMock(status),
  useCreateProject: () => mutation(),
  useUpdateProject: () => mutation(),
  useDeleteProject: () => mutation(),
}))

const useAllTasksMock = vi.fn()
const useTasksByProjectMock = vi.fn()
const useCompleteTaskMock = vi.fn()
vi.mock('../hooks/useTasks', () => ({
  useAllTasks: (status?: string) => useAllTasksMock(status),
  useTasksByProject: (projectId: string, status?: string) => useTasksByProjectMock(projectId, status),
  useCompleteTask: (projectId?: string) => useCompleteTaskMock(projectId),
  useDeleteTask: () => mutation(),
  useCreateTask: () => mutation(),
}))

const goal: Goal = {
  id: 'g1',
  title: 'Ship the thing',
  status: 'active',
  created_at: '2026-04-01T00:00:00Z',
  updated_at: '2026-04-01T00:00:00Z',
}

function makeProject(overrides: Partial<Project>): Project {
  return {
    id: 'p?',
    name: 'demo',
    title: 'Demo',
    status: 'active',
    area: 'engineering',
    priority: 3,
    goal_id: 'g1',
    created_at: '2026-04-01T00:00:00Z',
    updated_at: '2026-05-01T00:00:00Z',
    ...overrides,
  }
}

function makeTask(overrides: Partial<Task>): Task {
  return {
    id: 't?',
    title: 'a task',
    status: 'pending',
    area: 'unsorted', // [F0925-23]
    priority: 3,
    created_at: '2026-04-01T00:00:00Z',
    updated_at: '2026-05-01T00:00:00Z',
    ...overrides,
  }
}

// active project: 1 done, 1 open
const pActive = makeProject({ id: 'p-active', status: 'active' })
// completed project — excluded from the backend's default (active-only)
// response; only reachable via status=all.
const pDone = makeProject({ id: 'p-done', status: 'completed' })

const allProjects = [pActive, pDone]
const activeOnlyProjects = allProjects.filter((p) => p.status === 'active')

const allTasks: Task[] = [
  makeTask({ id: 't1', project_id: 'p-active', status: 'completed' }),
  makeTask({ id: 't2', project_id: 'p-active', status: 'pending' }),
  makeTask({ id: 't3', project_id: 'p-done', status: 'completed' }),
  makeTask({ id: 't4', project_id: 'p-done', status: 'completed' }),
  makeTask({ id: 't5', project_id: 'p-done', status: 'pending' }),
]

function renderPage() {
  return render(
    <MemoryRouter>
      <GtdPage />
    </MemoryRouter>,
  )
}

beforeEach(() => {
  useGoalsMock.mockReset()
  useProjectsMock.mockReset()
  useAllTasksMock.mockReset()
  useTasksByProjectMock.mockReset()
  useCompleteTaskMock.mockReset()

  useGoalsMock.mockReturnValue({ data: [goal], isLoading: false, isError: false })
  // Mirrors the real backend: status unset -> active only, 'all' -> everything.
  useProjectsMock.mockImplementation((status?: string) => ({
    data: status === 'all' ? allProjects : activeOnlyProjects,
    isLoading: false,
    isError: false,
  }))
  useAllTasksMock.mockReturnValue({ data: allTasks, isLoading: false, isError: false })
  useTasksByProjectMock.mockReturnValue({ data: [], isLoading: false, isError: false })
  useCompleteTaskMock.mockReturnValue({ mutateAsync: vi.fn() })
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('GtdPage goal progress rollup', () => {
  it("requests projects with status='all' so completed projects stay mapped to their goal", () => {
    renderPage()

    expect(useProjectsMock).toHaveBeenCalledWith('all')
  })

  it("counts tasks from a completed project into the goal's progress (3 / 5, not 1 / 2)", () => {
    renderPage()

    // Bug: with only the active project visible, p-done's 3 tasks (2 done,
    // 1 open) have no goal_id mapping and vanish -> card would read "1 / 2".
    // Fix: with status=all, both projects map to g1 -> "3 / 5".
    expect(screen.getByText('3 / 5')).toBeInTheDocument()
    expect(screen.queryByText('1 / 2')).not.toBeInTheDocument()
  })
})

// [F1224-703] A count that has not been read is not zero.
describe('GtdPage goal progress before it is known', () => {
  const ready = <T,>(data: T) => ({ data, isLoading: false, isError: false })
  const waiting = { data: undefined, isLoading: true, isError: false }
  const failed = { data: undefined, isLoading: false, isError: true }

  // [F1224-703]
  it('shows no progress before it is known', () => {
    useGoalsMock.mockReturnValue(ready([{ ...goal, due_date: '2099-01-01T00:00:00Z' }]))
    useAllTasksMock.mockReturnValue(waiting)
    const page = () => (
      <MemoryRouter>
        <GtdPage />
      </MemoryRouter>
    )
    const { rerender } = render(page())
    const card = () => screen.getByRole('heading', { name: goal.title }).closest('article')!
    const bar = () => within(card()).queryByLabelText(/tasks/i)
    const due = () => within(card()).getByText(/d left/)

    expect(card().textContent).not.toContain('0 / 0')
    expect(bar()).toBeNull()
    expect(within(card()).getByRole('status')).toBeInTheDocument()
    expect(due()).toBeInTheDocument()

    useAllTasksMock.mockReturnValue(ready(allTasks))
    rerender(page())
    expect(within(card()).getByText('3 / 5')).toBeInTheDocument()
    expect(bar()).not.toBeNull()
    expect(within(card()).queryByRole('status')).toBeNull()

    // A later refetch that fails keeps the numbers already read.
    useAllTasksMock.mockReturnValue({ data: allTasks, isLoading: false, isError: true })
    rerender(page())
    expect(within(card()).getByText('3 / 5')).toBeInTheDocument()

    // Either query failing means unknown, even while the other is still loading.
    for (const [projects, tasks] of [[ready(allProjects), failed], [failed, waiting]]) {
      useProjectsMock.mockReturnValue(projects)
      useAllTasksMock.mockReturnValue(tasks)
      rerender(page())
      expect(within(card()).getByText('—')).toBeInTheDocument()
      expect(card().textContent).not.toContain('0 / 0')
      expect(bar()).toBeNull()
      expect(within(card()).queryByRole('status')).toBeNull()
      expect(due()).toBeInTheDocument()
    }

    // Control: a goal that really has no tasks still reads 0 / 0.
    useProjectsMock.mockReturnValue(ready(allProjects))
    useAllTasksMock.mockReturnValue(ready([]))
    rerender(page())
    expect(within(card()).getByText('0 / 0')).toBeInTheDocument()
  })
})

// [F1224-763]
describe('GtdPage add menu', () => {
  // [F1224-763]
  it('the add menu works from the keyboard', async () => {
    const user = userEvent.setup()
    renderPage()
    const add = screen.getByRole('button', { name: 'Add' })
    const item = (name: string) => screen.getByRole('menuitem', { name })
    const open = async () => {
      add.focus()
      await user.keyboard('{Enter}')
      expect(item('Add Goal')).toHaveFocus()
    }
    expect(add).toHaveAttribute('aria-haspopup', 'menu')

    await open()
    expect(add.getAttribute('aria-controls')).toBe(screen.getByRole('menu').id)
    expect(screen.getByRole('menu').id).not.toBe('')
    await user.keyboard('{ArrowDown}')
    expect(item('Add Project')).toHaveFocus()
    await user.keyboard('{ArrowDown}')
    expect(item('Add Task')).toHaveFocus()
    await user.keyboard('{ArrowDown}')
    expect(item('Add Goal')).toHaveFocus()
    await user.keyboard('{ArrowUp}')
    expect(item('Add Task')).toHaveFocus()
    await user.keyboard('{Home}')
    expect(item('Add Goal')).toHaveFocus()
    await user.keyboard('{End}')
    expect(item('Add Task')).toHaveFocus()

    for (const key of ['{Escape}', '{Tab}', '{Shift>}{Tab}{/Shift}']) {
      if (!screen.queryByRole('menu')) await open()
      await user.keyboard(key)
      expect(screen.queryByRole('menu')).toBeNull()
      expect(add).toHaveFocus()
    }

    await open()
    await user.keyboard('{End}')
    await user.keyboard('{Enter}')
    expect(screen.queryByRole('menu')).toBeNull()
    expect(screen.getByRole('dialog')).toHaveAccessibleName('Add Task')
  })
})

// [F1224-701] A closed dialog puts the focus back where it was opened from.
describe('GtdPage focus after closing a dialog', () => {
  const closeDialog = () => act(() => screen.getByRole<HTMLDialogElement>('dialog').close())

  // [F1224-701]
  it('closing an add dialog returns to the add button', async () => {
    const user = userEvent.setup()
    const { unmount } = renderPage()
    const add = screen.getByRole('button', { name: 'Add' })

    // The menu item that opened the dialog is gone by then.
    for (const item of ['Add Goal', 'Add Project', 'Add Task']) {
      await user.click(add)
      await user.click(screen.getByRole('menuitem', { name: item }))
      closeDialog()
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(add).toHaveFocus()
    }

    // Control: the edit dialog goes back to the card's own button.
    const edit = screen.getByRole('button', { name: 'Edit goal' })
    await user.click(edit)
    closeDialog()
    expect(edit).toHaveFocus()
    unmount()

    // Control: an opener that stays on the page keeps the focus.
    useGoalsMock.mockReturnValue({ data: [], isLoading: false, isError: false })
    renderPage()
    const addGoal = screen.getByRole('button', { name: 'Add Goal' })
    await user.click(addGoal)
    closeDialog()
    expect(addGoal).toHaveFocus()
  })
})

// [F1224-644] The deleted item takes its buttons with it; focus goes to the section heading.
describe('GtdPage focus after a delete', () => {
  // [F1224-644]
  it('moves focus to the section after a delete', async () => {
    // No project_id, so expanding the row does not load decisions.
    useAllTasksMock.mockReturnValue({
      data: [makeTask({ id: 't9', title: 'loose task' })],
      isLoading: false,
      isError: false,
    })
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    renderPage()
    const heading = (name: string) => screen.getByRole('heading', { level: 2, name })
    const [tasks, goals, projects] = [heading('Tasks'), heading('Goals'), heading('Projects')]
    const focused = [tasks, goals, projects].map((h) => vi.spyOn(h, 'focus'))

    await user.click(screen.getByText('loose task'))
    await user.click(screen.getByRole('button', { name: 'Delete task' }))
    await waitFor(() => expect(document.activeElement).toBe(tasks))

    await user.click(screen.getByRole('button', { name: 'Edit goal' }))
    await user.click(screen.getByRole('button', { name: 'Delete goal' }))
    await waitFor(() => expect(document.activeElement).toBe(goals))

    await user.click(screen.getAllByRole('button', { name: 'Edit project' })[0])
    await user.click(screen.getByRole('button', { name: 'Delete project' }))
    await waitFor(() => expect(document.activeElement).toBe(projects))
    // Deleting far down a long list must not jump back up to the heading.
    for (const focus of focused) expect(focus.mock.calls).toEqual([[{ preventScroll: true }]])
  })
})

// [F1224-760] A read that failed is not a list with nothing in it.
describe('GtdPage when a read fails', () => {
  const sections = [
    { name: 'Goals', mock: useGoalsMock, blank: 'No goals', row: goal.title, data: [goal] },
    { name: 'Projects', mock: useProjectsMock, blank: 'No projects', row: 'Demo', data: allProjects },
    { name: 'Tasks', mock: useAllTasksMock, blank: 'No tasks', row: 'a task', data: allTasks },
  ]
  const section = (name: string) =>
    screen.getByRole('heading', { level: 2, name }).closest('section')!

  // [F1224-760]
  it.each(sections)('a failed read is not an empty list: $name', async ({ name, mock, blank, row, data }) => {
    const refetch = vi.fn()
    mock.mockReturnValue({ data: undefined, isLoading: false, isError: true, refetch })
    const user = userEvent.setup()
    const { unmount } = renderPage()

    const failed = within(section(name))
    expect(failed.getByRole('alert')).toHaveTextContent('Failed to load')
    expect(failed.queryByText(blank)).toBeNull()
    // The other two sections are as before.
    expect(screen.getAllByRole('alert')).toHaveLength(1)
    await user.click(failed.getByRole('button', { name: 'Retry' }))
    expect(refetch).toHaveBeenCalledTimes(1)
    unmount()

    // What was already read stays on screen when a later read fails.
    mock.mockReturnValue({ data, isLoading: false, isError: true, refetch })
    renderPage()
    expect(within(section(name)).getAllByText(row).length).toBeGreaterThan(0)
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
