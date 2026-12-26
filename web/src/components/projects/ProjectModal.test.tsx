import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import i18next from 'i18next'
import { apiFetch } from '../../lib/api'
import { ProjectModal } from './ProjectModal'
import { useToastStore } from '../../stores/toastStore'
import type { Goal, Project } from '../../types/api'

const createMutateAsync = vi.fn()
const updateMutateAsync = vi.fn()
const useCreateProjectMock = vi.fn()
const useUpdateProjectMock = vi.fn()

// Delete goes through the real hook so the assertions land on fetch.
vi.mock('../../hooks/useProjects', async (importOriginal) => ({
  useDeleteProject: (await importOriginal<Record<string, unknown>>()).useDeleteProject,
  useCreateProject: () => useCreateProjectMock(),
  useUpdateProject: () => useUpdateProjectMock(),
}))

function makeMutation(impl: typeof createMutateAsync, isPending = false) {
  return { mutateAsync: impl, isPending }
}

const sampleGoals: Goal[] = [
  { id: 'g1', title: 'Goal A', status: 'active', created_at: '', updated_at: '' },
]

const sampleProject: Project = {
  id: 'proj-1',
  name: 'my-project',
  title: 'My Project',
  description: 'A cool project',
  area: 'Engineering',
  status: 'active',
  priority: 3,
  goal_id: 'g1',
  created_at: '2026-01-01T00:00:00.000Z',
  updated_at: '2026-01-01T00:00:00.000Z',
}

function renderCreateModal({ goals = sampleGoals, onClose = vi.fn() } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return {
    ...render(
      <QueryClientProvider client={client}>
        <ProjectModal goals={goals} onClose={onClose} />
      </QueryClientProvider>,
    ),
    onClose,
  }
}

function renderEditModal({ entity = sampleProject, goals = sampleGoals, onClose = vi.fn() } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return {
    ...render(
      <QueryClientProvider client={client}>
        <ProjectModal entity={entity} goals={goals} onClose={onClose} />
      </QueryClientProvider>,
    ),
    onClose,
  }
}

beforeEach(() => {
  createMutateAsync.mockReset()
  updateMutateAsync.mockReset()
  useCreateProjectMock.mockReturnValue(makeMutation(createMutateAsync))
  useUpdateProjectMock.mockReturnValue(makeMutation(updateMutateAsync))
  useToastStore.setState({ toasts: [] })
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('ProjectModal — Create mode', () => {
  it('renders create title and focuses title input', () => {
    renderCreateModal()
    expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent('Add Project')
    expect(document.activeElement).toBe(
      screen.getByLabelText(/^Title/i, { selector: 'input' }),
    )
  })

  it('shows required errors for title and slug on empty submit', async () => {
    const user = userEvent.setup()
    renderCreateModal()
    await user.click(screen.getByRole('button', { name: 'Add project' }))
    expect(screen.getByText('Title is required')).toBeInTheDocument()
    expect(screen.getByText('Slug is required')).toBeInTheDocument()
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  it('rejects an invalid slug with a clear error', async () => {
    const user = userEvent.setup()
    renderCreateModal()
    await user.type(screen.getByLabelText(/^Title/i, { selector: 'input' }), 'My project')
    await user.type(screen.getByLabelText(/Repo \/ slug name/i), 'Bad Slug')
    await user.click(screen.getByRole('button', { name: 'Add project' }))
    expect(
      screen.getByText('Use lowercase letters, digits, and single hyphens only'),
    ).toBeInTheDocument()
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  it('shows slug suggestion and applies it on click', async () => {
    const user = userEvent.setup()
    renderCreateModal()
    await user.type(
      screen.getByLabelText(/^Title/i, { selector: 'input' }),
      'My Cool Project',
    )
    const suggestion = screen.getByRole('button', { name: /Suggested: my-cool-project/i })
    expect(suggestion).toBeInTheDocument()
    await user.click(suggestion)
    expect(
      (screen.getByLabelText(/Repo \/ slug name/i) as HTMLInputElement).value,
    ).toBe('my-cool-project')
    expect(
      screen.queryByRole('button', { name: /Suggested: my-cool-project/i }),
    ).toBeNull()
  })

  it('submits with trimmed payload + numeric priority + null goal_id', async () => {
    createMutateAsync.mockResolvedValue({})
    const user = userEvent.setup()
    const { onClose } = renderCreateModal({ goals: [] })
    await user.type(screen.getByLabelText(/^Title/i, { selector: 'input' }), 'Project Title')
    await user.type(screen.getByLabelText(/Repo \/ slug name/i), 'project-slug')
    await user.click(screen.getByRole('button', { name: 'Add project' }))
    await waitFor(() => expect(createMutateAsync).toHaveBeenCalledTimes(1))
    expect(createMutateAsync).toHaveBeenCalledWith({
      name: 'project-slug',
      title: 'Project Title',
      area: undefined,
      description: undefined,
      goal_id: null,
      priority: 3,
    })
    expect(useToastStore.getState().toasts[0]?.message).toBe('Project created')
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  it('maps 409 conflict to nameExists error', async () => {
    createMutateAsync.mockRejectedValue(new Error('409: conflict'))
    const user = userEvent.setup()
    renderCreateModal()
    await user.type(screen.getByLabelText(/^Title/i, { selector: 'input' }), 'X')
    await user.type(screen.getByLabelText(/Repo \/ slug name/i), 'taken-slug')
    await user.click(screen.getByRole('button', { name: 'Add project' }))
    await waitFor(() => {
      expect(
        screen.getByText('A project with this slug already exists'),
      ).toBeInTheDocument()
    })
  })

  it('renders a priority radio group with 5 options', () => {
    renderCreateModal()
    const group = screen.getByRole('radiogroup', { name: 'Priority' })
    expect(group).toBeInTheDocument()
    const radios = screen.getAllByRole('radio')
    expect(radios).toHaveLength(5)
    expect(radios[2]).toHaveAttribute('aria-checked', 'true')
  })

  it('updates selected priority when clicking another level', async () => {
    const user = userEvent.setup()
    renderCreateModal()
    const radios = screen.getAllByRole('radio')
    await user.click(radios[4])
    expect(radios[4]).toHaveAttribute('aria-checked', 'true')
    expect(radios[2]).toHaveAttribute('aria-checked', 'false')
  })

  it('renders linked-goal select only when goals exist', () => {
    renderCreateModal({ goals: [] })
    expect(screen.queryByLabelText(/Linked goal/i)).toBeNull()
  })

  it('confirms before closing dirty form', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const user = userEvent.setup()
    const { onClose } = renderCreateModal()
    await user.type(screen.getByLabelText(/^Title/i, { selector: 'input' }), 'X')
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(confirmSpy).toHaveBeenCalled()
    expect(onClose).not.toHaveBeenCalled()
  })
})

describe('ProjectModal — Edit mode', () => {
  it('renders edit title and pre-fills fields from entity', () => {
    renderEditModal()
    expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent('Edit Project')
    expect((screen.getByLabelText(/^Title/i, { selector: 'input' }) as HTMLInputElement).value).toBe('My Project')
    const nameInput = screen.getByLabelText(/Repo \/ slug name/i) as HTMLInputElement
    expect(nameInput.value).toBe('my-project')
  })

  it('slug field is disabled in Edit mode', () => {
    renderEditModal()
    const nameInput = screen.getByLabelText(/Repo \/ slug name/i) as HTMLInputElement
    expect(nameInput.disabled).toBe(true)
  })

  it('submit button is disabled when form is pristine in Edit mode', () => {
    renderEditModal()
    const submitBtn = screen.getByRole('button', { name: 'Save changes' })
    expect(submitBtn).toBeDisabled()
  })

  it('submit button becomes enabled after a field change', async () => {
    const user = userEvent.setup()
    renderEditModal()
    const titleInput = screen.getByLabelText(/^Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'Updated project name')
    expect(screen.getByRole('button', { name: 'Save changes' })).not.toBeDisabled()
  })

  it('calls useUpdateProject with entity id and updated fields', async () => {
    updateMutateAsync.mockResolvedValue({})
    const user = userEvent.setup()
    const { onClose } = renderEditModal()
    const titleInput = screen.getByLabelText(/^Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'Updated Project')
    await user.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(updateMutateAsync).toHaveBeenCalledTimes(1))
    expect(updateMutateAsync).toHaveBeenCalledWith(
      expect.objectContaining({ id: 'proj-1', title: 'Updated Project' }),
    )
    expect(useToastStore.getState().toasts[0]?.message).toBe('Project updated')
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  it('does not call createProject in Edit mode', async () => {
    updateMutateAsync.mockResolvedValue({})
    const user = userEvent.setup()
    renderEditModal()
    const titleInput = screen.getByLabelText(/^Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'Changed')
    await user.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(updateMutateAsync).toHaveBeenCalled())
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  it('shows save-failed error on update 5xx', async () => {
    updateMutateAsync.mockRejectedValue(new Error('500: server error'))
    const user = userEvent.setup()
    const { onClose } = renderEditModal()
    const titleInput = screen.getByLabelText(/^Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'Changed')
    await user.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => {
      expect(screen.getByText('Could not save. Try again.')).toBeInTheDocument()
    })
    expect(onClose).not.toHaveBeenCalled()
  })

  it('does not show slug suggestion in Edit mode', async () => {
    const user = userEvent.setup()
    renderEditModal()
    const titleInput = screen.getByLabelText(/^Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'A new title here')
    // No suggestion button should appear in edit mode
    expect(screen.queryByRole('button', { name: /Suggested:/i })).toBeNull()
  })

  it('renders status select with all ProjectStatus options', () => {
    renderEditModal()
    const select = screen.getByLabelText(/^Status/i, { selector: 'select' }) as HTMLSelectElement
    const options = Array.from(select.options).map((o) => o.value)
    expect(options).toEqual(['active', 'on_hold', 'completed', 'archived'])
  })
})

// ---- delete ----

interface FetchCall {
  method: string
  url: string
}

/** Stubs fetch and records calls; `onDelete` answers the DELETE request. */
function stubFetch(onDelete: () => Promise<Response>): FetchCall[] {
  const calls: FetchCall[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init?: RequestInit) => {
      const method = init?.method ?? 'GET'
      calls.push({ method, url })
      if (method === 'DELETE') return onDelete()
      return Promise.resolve(new Response('[]', { status: 200 }))
    }),
  )
  return calls
}

const deleted = () => Promise.resolve(new Response('{"deleted":true}', { status: 200 }))
const rejected = (status: number, error: string) => () =>
  Promise.resolve(new Response(JSON.stringify({ error }), { status }))
const never = () => new Promise<Response>(() => {})

/** Active list and detail queries, so refetches are visible as GETs. They are
 *  separate components: the detail one must not re-render with the list, just
 *  as the detail page is gone after onDeleted. */
function ProjectListQuery() {
  useQuery({ queryKey: ['projects'], queryFn: () => apiFetch('/api/projects') })
  return null
}

function ProjectDetailQuery() {
  useQuery({
    queryKey: ['projects', sampleProject.id],
    queryFn: () => apiFetch(`/api/projects/${sampleProject.id}`),
  })
  return null
}

function renderForDelete(onDeleted?: () => void) {
  const onClose = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <ProjectListQuery />
      <ProjectDetailQuery />
      <ProjectModal entity={sampleProject} goals={sampleGoals} onClose={onClose} onDeleted={onDeleted} />
    </QueryClientProvider>,
  )
  return { onClose }
}

const deletes = (calls: FetchCall[]) => calls.filter((c) => c.method === 'DELETE')
const reads = (calls: FetchCall[], path: string) =>
  calls.filter((c) => c.method === 'GET' && c.url.endsWith(path)).length
const DETAIL = `/api/projects/${sampleProject.id}`

describe('ProjectModal — delete', () => {
  beforeEach(() => {
    useToastStore.setState({ toasts: [] })
  })

  afterEach(async () => {
    vi.unstubAllGlobals()
    await i18next.changeLanguage('en')
  })

  // [F1224-167]
  it('deletes project after confirm', async () => {
    const calls = stubFetch(deleted)
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    const { onClose } = renderForDelete()

    await user.click(screen.getByRole('button', { name: 'Delete project' }))

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining(sampleProject.title))
    expect(deletes(calls)).toEqual([{ method: 'DELETE', url: DETAIL }])
    await waitFor(() => expect(reads(calls, '/api/projects')).toBe(2))
    expect(useToastStore.getState().toasts.map((t) => t.message)).toEqual(['Project deleted'])
    expect(updateMutateAsync).not.toHaveBeenCalled()
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  // [F1224-167]
  it('cancel keeps project', async () => {
    const calls = stubFetch(deleted)
    vi.spyOn(window, 'confirm').mockReturnValue(false)
    const user = userEvent.setup()
    const { onClose } = renderForDelete()

    await user.click(screen.getByRole('button', { name: 'Delete project' }))

    expect(deletes(calls)).toEqual([])
    expect(onClose).not.toHaveBeenCalled()
    expect(updateMutateAsync).not.toHaveBeenCalled()
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  // [F1224-167]
  it('shows blocked message', async () => {
    await i18next.changeLanguage('zh-TW')
    stubFetch(rejected(409, 'project has tasks'))
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    const { onClose } = renderForDelete()

    await user.click(screen.getByRole('button', { name: '刪除專案' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      '這個專案底下還有任務（含已完成），請先刪除任務；若只是結束專案，請把狀態改為封存。', // [F1224-645]
    )
    expect(screen.getByRole('dialog')).toHaveAttribute('open')
    expect(onClose).not.toHaveBeenCalled()
  })

  // [F1224-167]
  it('hides delete in create mode', () => {
    renderCreateModal()
    expect(screen.queryByRole('button', { name: 'Delete project' })).toBeNull()
  })

  // [F1224-167]
  it('calls onDeleted', async () => {
    const calls = stubFetch(deleted)
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const onDeleted = vi.fn()
    const user = userEvent.setup()
    renderForDelete(onDeleted)
    await waitFor(() => expect(reads(calls, DETAIL)).toBe(1))

    await user.click(screen.getByRole('button', { name: 'Delete project' }))

    await waitFor(() => expect(onDeleted).toHaveBeenCalledTimes(1))
    await waitFor(() => expect(reads(calls, '/api/projects')).toBe(2))
    expect(reads(calls, DETAIL)).toBe(1)
  })

  // [F1224-167]
  it('disables actions while deleting', async () => {
    const calls = stubFetch(never)
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    renderForDelete()
    await user.type(screen.getByLabelText(/Title/i, { selector: 'input' }), '!')
    const save = screen.getByRole('button', { name: 'Save changes' })
    const remove = screen.getByRole('button', { name: 'Delete project' })
    expect(save).toBeEnabled()

    await user.click(remove)

    await waitFor(() => expect(remove).toBeDisabled())
    expect(save).toBeDisabled()
    await user.click(remove)
    expect(deletes(calls)).toHaveLength(1)
    expect(updateMutateAsync).not.toHaveBeenCalled()
  })

  // [F1224-167]
  it('disables delete while saving', () => {
    useUpdateProjectMock.mockReturnValue({ mutateAsync: updateMutateAsync, isPending: true })
    stubFetch(deleted)
    renderForDelete()
    expect(screen.getByRole('button', { name: 'Delete project' })).toBeDisabled()
  })

  // [F1224-167]
  it('refetches after failed delete', async () => {
    await i18next.changeLanguage('zh-TW')
    const calls = stubFetch(rejected(404, 'project not found'))
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    const { onClose } = renderForDelete()
    await waitFor(() => expect(reads(calls, '/api/projects')).toBe(1))

    await user.click(screen.getByRole('button', { name: '刪除專案' }))

    // [F1224-643] A 404 means it is already gone: say so and close.
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(useToastStore.getState().toasts.map(({ type, message }) => ({ type, message }))).toEqual([
      { type: 'info', message: '這筆資料已經不存在。' },
    ])
    await waitFor(() => expect(reads(calls, '/api/projects')).toBe(2))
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

// [F1224-643] Nothing to retry when the project is already gone.
describe('ProjectModal — delete something already gone', () => {
  beforeEach(() => {
    useToastStore.setState({ toasts: [] })
  })

  afterEach(async () => {
    vi.unstubAllGlobals()
    await i18next.changeLanguage('en')
  })

  async function deleteWith(status: number) {
    stubFetch(rejected(status, 'nope'))
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    const onDeleted = vi.fn()
    render(<h2 id="gtd-projects-heading" tabIndex={-1}>Projects</h2>)
    const heading = screen.getByRole('heading', { name: 'Projects' })
    const { onClose } = renderForDelete(onDeleted)
    await user.click(screen.getByRole('button', { name: 'Delete project' }))
    return { onClose, onDeleted, heading }
  }

  const toasts = () => useToastStore.getState().toasts.map(({ type, message }) => ({ type, message }))

  // [F1224-643] [F1224-644]
  it('closes when the item is already gone', async () => {
    const { onClose, onDeleted, heading } = await deleteWith(404)

    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(onDeleted).toHaveBeenCalledTimes(1)
    expect(toasts()).toEqual([{ type: 'info', message: 'It no longer exists.' }])
    expect(screen.queryByText(/Try again/)).toBeNull()
    await waitFor(() => expect(document.activeElement).toBe(heading))
  })

  // [F1224-643] Control: any other failure stays in the dialog.
  it('stays open when the delete fails for another reason', async () => {
    const { onClose, onDeleted, heading } = await deleteWith(500)

    expect(await screen.findByRole('alert')).toHaveTextContent('Could not delete. Try again.')
    await twoFrames()
    expect(onClose).not.toHaveBeenCalled()
    expect(onDeleted).not.toHaveBeenCalled()
    expect(toasts()).toEqual([])
    expect(document.activeElement).not.toBe(heading)
  })
})

// [F1224-646]
describe('ProjectModal — focus after a slow failure', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('gives the focus back to the delete button', async () => {
    let fail = () => {}
    stubFetch(
      () =>
        new Promise<Response>((resolve) => {
          fail = () => resolve(new Response('{"error":"boom"}', { status: 500 }))
        }),
    )
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    renderForDelete()
    const remove = screen.getByRole('button', { name: 'Delete project' })

    remove.focus()
    await user.keyboard('{Enter}')
    await waitFor(() => expect(remove).toBeDisabled())
    dropFocus()
    fail()
    await waitFor(() => expect(remove).toHaveFocus())

    // Control: someone who moved on is left where they are.
    await user.keyboard('{Enter}')
    await waitFor(() => expect(remove).toBeDisabled())
    const title = screen.getByLabelText(/Title/i, { selector: 'input' })
    title.focus()
    fail()
    await waitFor(() => expect(remove).toBeEnabled())
    await twoFrames()
    expect(title).toHaveFocus()
  })

  it('gives the focus back to the save button', async () => {
    const mutation = { mutateAsync: updateMutateAsync, isPending: false, isError: false }
    useUpdateProjectMock.mockImplementation(() => mutation)
    const user = userEvent.setup()
    renderEditModal()
    const title = screen.getByLabelText(/Title/i, { selector: 'input' })
    await user.type(title, '!')
    const save = screen.getByRole('button', { name: 'Save changes' })

    save.focus()
    mutation.isPending = true
    fireEvent.change(title, { target: { value: 'a' } }) // re-render
    expect(screen.getByRole('button', { name: /Saving|Submitting/ })).toBeDisabled()
    dropFocus()
    mutation.isPending = false
    mutation.isError = true
    fireEvent.change(title, { target: { value: 'ab' } })

    expect(save).toHaveFocus()
  })
})
