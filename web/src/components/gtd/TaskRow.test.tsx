// [F0929-53] TaskRow's PR link href must go through the shared safeHref()
// scheme allowlist (http/https/wbt, control-char/leading-whitespace
// rejection) instead of a hand-rolled `startsWith('https://')` guard, so it
// gets the same XSS hardening as KnowledgeCard.tsx's link.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render as rtlRender, renderHook, screen, act, waitFor } from '@testing-library/react'
import { useCompleteTask } from '../../hooks/useTasks'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import i18next from 'i18next'
import { TaskRow } from './TaskRow'
import { apiFetch } from '../../lib/api'
import { useToastStore } from '../../stores/toastStore'
import type { Task } from '../../types/api'

function makeTask(overrides: Partial<Task>): Task {
  return {
    id: 't1',
    project_id: null,
    title: 'Ship the thing',
    status: 'in_progress',
    area: 'Engineering',
    priority: 3,
    created_at: '2026-05-01T00:00:00Z',
    updated_at: '2026-05-01T00:00:00Z',
    ...overrides,
  }
}

// TaskRow holds a delete mutation, so every render needs a query client.
function render(ui: React.ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return rtlRender(ui, {
    wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  })
}

function renderRow(pr_url: string) {
  return render(
    <ul>
      <TaskRow task={makeTask({ pr_url })} expanded onToggle={() => {}} />
    </ul>,
  )
}

describe('TaskRow PR link safety', () => {
  it('renders https PR links as-is', () => {
    renderRow('https://github.com/org/repo/pull/1')
    expect(screen.getByRole('link', { name: 'https://github.com/org/repo/pull/1' })).toHaveAttribute(
      'href',
      'https://github.com/org/repo/pull/1',
    )
  })

  it('neutralises javascript: PR links to #', () => {
    renderRow('javascript:alert(1)')
    expect(screen.getByRole('link', { name: 'javascript:alert(1)' })).toHaveAttribute('href', '#')
  })

  it('allows wbt: PR links via safeHref', () => {
    renderRow('wbt://internal-artifact/1')
    expect(screen.getByRole('link', { name: 'wbt://internal-artifact/1' })).toHaveAttribute(
      'href',
      'wbt://internal-artifact/1',
    )
  })
})

function renderTask(overrides: Partial<Task>) {
  return render(
    <ul>
      <TaskRow task={makeTask(overrides)} expanded={false} onToggle={() => {}} />
    </ul>,
  )
}

describe('TaskRow status badge', () => {
  // [F1224-161]
  it('pending is not on hold', () => {
    renderTask({ status: 'pending' })
    expect(screen.getByText('Pending')).toBeInTheDocument()
    expect(screen.queryByText('On Hold')).toBeNull()
  })

  // [F1224-161]
  it.each([
    ['in_progress', 'Active'],
    ['cancelled', 'Archived'],
    ['completed', 'Completed'],
  ] as const)('maps task statuses: %s', (status, label) => {
    renderTask({ status })
    expect(screen.getByText(label)).toBeInTheDocument()
  })
})

describe('TaskRow due date', () => {
  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  // [F1224-163]
  it('due date follows ui language', async () => {
    await i18next.changeLanguage('zh-TW')
    renderTask({ due_date: '2026-03-05T12:00:00Z' })
    expect(screen.getByText('3月5日')).toBeInTheDocument()

    await act(async () => {
      await i18next.changeLanguage('en')
    })
    expect(screen.getByText('Mar 5')).toBeInTheDocument()
  })
})

// [F1224-324] A task due today is not overdue until the day ends in Taipei,
// whatever zone the browser is in.
describe('TaskRow overdue colour', () => {
  beforeEach(() => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    // Positive control: the zone switch really happened.
    expect(new Date('2026-12-24T00:00:00Z').getDate()).toBe(23)
    vi.useFakeTimers({ toFake: ['Date'] })
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllEnvs()
  })

  const colour = (due: string, now: string) => {
    vi.setSystemTime(new Date(now))
    const view = renderTask({ due_date: due })
    const color = screen.getByText(/^Dec \d+$/).style.color
    view.unmount()
    return color
  }

  it.each([
    ['2026-12-24T00:00:00Z', '2026-12-24T01:00:00Z', 'var(--color-text-muted)'],
    ['2026-12-24T00:00:00Z', '2026-12-24T15:59:59Z', 'var(--color-text-muted)'],
    ['2026-12-24T08:00:00+08:00', '2026-12-24T15:59:59Z', 'var(--color-text-muted)'],
    ['2026-12-24T00:00:00Z', '2026-12-24T16:00:00Z', 'var(--color-error)'],
    ['2026-12-24T03:00:00Z', '2026-12-24T03:00:01Z', 'var(--color-error)'],
  ])('due %s at %s is %s', (due, now, expected) => {
    expect(colour(due, now)).toBe(expected)
  })
})

// focusHeading runs one frame later; wait two before saying focus did not move.
const twoFrames = () =>
  new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())))

// [F1224-646] A browser drops the focus of a button that becomes disabled. jsdom keeps
// it there and ignores blur() on it, so take the focus away and remove its holder.
function dropFocus() {
  const holder = document.body.appendChild(document.createElement('input'))
  holder.focus()
  holder.remove()
  expect(document.body).toHaveFocus()
}

describe('TaskRow delete', () => {
  let calls: { method: string; url: string }[] = []
  let onDelete: () => Promise<Response>

  beforeEach(() => {
    calls = []
    onDelete = () => Promise.resolve(new Response('{"deleted":true}', { status: 200 }))
    useToastStore.setState({ toasts: [] })
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string, init?: RequestInit) => {
        const method = init?.method ?? 'GET'
        calls.push({ method, url })
        if (method === 'DELETE') return onDelete()
        return Promise.resolve(new Response('[]', { status: 200 }))
      }),
    )
  })

  afterEach(() => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
  })

  /** Active task and project lists, so an invalidation shows as a second GET. */
  function Lists() {
    useQuery({ queryKey: ['tasks', 'active'], queryFn: () => apiFetch('/api/tasks') })
    useQuery({ queryKey: ['projects'], queryFn: () => apiFetch('/api/projects') })
    return null
  }

  function renderExpanded(onToggle: () => void = () => {}) {
    return render(
      <>
        <Lists />
        <ul>
          <TaskRow task={makeTask({})} expanded onToggle={onToggle} />
        </ul>
      </>,
    )
  }

  const reads = (path: string) => calls.filter((c) => c.method === 'GET' && c.url.endsWith(path)).length
  const deletes = () => calls.filter((c) => c.method === 'DELETE')
  const toasts = () => useToastStore.getState().toasts.map(({ type, message }) => ({ type, message }))
  const button = () => screen.getByRole('button', { name: 'Delete task' })

  // [F1224-168]
  it('deletes task and refreshes lists', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    renderExpanded()
    await waitFor(() => expect(reads('/api/projects')).toBe(1))

    await user.click(button())

    await waitFor(() => expect(reads('/api/tasks')).toBe(2))
    await waitFor(() => expect(reads('/api/projects')).toBe(2))
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining('Ship the thing'))
    expect(deletes()).toEqual([{ method: 'DELETE', url: '/api/tasks/t1' }])
    expect(toasts()).toEqual([{ type: 'success', message: 'Task deleted' }])
  })

  // [F1224-168]
  it('cancel keeps task', async () => {
    vi.spyOn(window, 'confirm').mockReturnValue(false)
    const user = userEvent.setup()
    renderExpanded()

    await user.click(button())

    expect(deletes()).toEqual([])
    expect(toasts()).toEqual([])
  })

  // [F1224-168]
  it('delete button does not toggle row', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const onToggle = vi.fn()
    const user = userEvent.setup()
    renderExpanded(onToggle)

    await user.click(button())
    button().focus()
    await user.keyboard('{Enter}')
    await user.keyboard(' ')

    expect(confirm).toHaveBeenCalledTimes(3)
    expect(onToggle).not.toHaveBeenCalled()
  })

  // [F1224-168]
  it('disables actions while deleting', async () => {
    onDelete = () => new Promise<Response>(() => {})
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    renderExpanded()

    await user.click(button())

    await waitFor(() => expect(button()).toBeDisabled())
    await user.click(button())
    expect(deletes()).toHaveLength(1)
  })

  // [F1224-168]
  it('shows an error toast when the delete fails', async () => {
    onDelete = () => Promise.resolve(new Response('{"error":"boom"}', { status: 500 }))
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    renderExpanded()

    await user.click(button())

    await waitFor(() => expect(toasts()).toEqual([{ type: 'error', message: 'Could not delete. Try again.' }]))
  })

  // [F1224-646]
  it('gives the focus back when a slow delete fails', async () => {
    let fail = () => {}
    onDelete = () =>
      new Promise<Response>((resolve) => {
        fail = () => resolve(new Response('{"error":"boom"}', { status: 500 }))
      })
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    render(<input aria-label="Elsewhere" />)
    renderExpanded()

    button().focus()
    await user.keyboard('{Enter}')
    await waitFor(() => expect(button()).toBeDisabled())
    dropFocus()
    fail()
    await waitFor(() => expect(button()).toBeEnabled())
    await waitFor(() => expect(button()).toHaveFocus())

    // Control: someone who moved on is left where they are.
    await user.keyboard('{Enter}')
    await waitFor(() => expect(button()).toBeDisabled())
    screen.getByLabelText('Elsewhere').focus()
    fail()
    await waitFor(() => expect(button()).toBeEnabled())
    await twoFrames()
    expect(screen.getByLabelText('Elsewhere')).toHaveFocus()
  })

  // [F1224-643] [F1224-644]
  it('says so when the task is already gone', async () => {
    await i18next.changeLanguage('zh-TW')
    onDelete = () => Promise.resolve(new Response('{"error":"task not found"}', { status: 404 }))
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    render(<h2 id="gtd-tasks-heading" tabIndex={-1}>Tasks</h2>)
    const heading = screen.getByRole('heading', { name: 'Tasks' })
    renderExpanded()

    await user.click(screen.getByRole('button', { name: '刪除任務' }))

    await waitFor(() => expect(toasts()).toEqual([{ type: 'info', message: '這筆資料已經不存在。' }]))
    await waitFor(() => expect(document.activeElement).toBe(heading))

    // Control: any other failure still asks to retry and leaves focus where it was.
    useToastStore.setState({ toasts: [] })
    heading.blur()
    onDelete = () => Promise.resolve(new Response('{"error":"boom"}', { status: 500 }))
    await user.click(screen.getByRole('button', { name: '刪除任務' }))

    await waitFor(() => expect(toasts()).toEqual([{ type: 'error', message: '刪除失敗，請重試。' }]))
    await twoFrames()
    expect(document.activeElement).not.toBe(heading)
    await act(async () => {
      await i18next.changeLanguage('en')
    })
  })
})

// [F1224-341] The failure toast of completing a task follows the language.
describe('useCompleteTask failure toast', () => {
  afterEach(async () => {
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    await i18next.changeLanguage('en')
  })

  // [F1224-341]
  it.each([
    ['en', 'Could not complete task. Try again.'],
    ['zh-TW', '無法完成任務，請再試一次。'],
  ])('is shown in %s', async (lng, message) => {
    await i18next.changeLanguage(lng)
    useToastStore.setState({ toasts: [] })
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('{}', { status: 500 }))))
    const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } })
    const { result } = renderHook(() => useCompleteTask(), {
      wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
    })

    await act(async () => {
      await result.current.mutateAsync('t1').catch(() => {})
    })

    expect(useToastStore.getState().toasts.map((toast) => toast.message)).toEqual([message])
  })
})

// [F1224-342]
describe('TaskRow due date west of Taipei', () => {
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
    render(
      <ul>
        <TaskRow task={makeTask({ due_date: due })} expanded={false} onToggle={() => {}} />
      </ul>,
    )
    expect(screen.getByText(shown)).toBeInTheDocument()
  })
})
