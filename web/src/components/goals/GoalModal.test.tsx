import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import i18next from 'i18next'
import { apiFetch } from '../../lib/api'
import { GoalModal } from './GoalModal'
import { useToastStore } from '../../stores/toastStore'
import type { Goal } from '../../types/api'

const createMutateAsync = vi.fn()
const updateMutateAsync = vi.fn()
const useCreateGoalMock = vi.fn()
const useUpdateGoalMock = vi.fn()

// Delete goes through the real hook so the assertions land on fetch.
vi.mock('../../hooks/useGoals', async (importOriginal) => ({
  useDeleteGoal: (await importOriginal<Record<string, unknown>>()).useDeleteGoal,
  useCreateGoal: () => useCreateGoalMock(),
  useUpdateGoal: () => useUpdateGoalMock(),
}))

function makeMutation(impl: typeof createMutateAsync, isPending = false) {
  return { mutateAsync: impl, isPending }
}

const sampleGoal: Goal = {
  id: 'goal-1',
  title: 'Run a marathon',
  area: 'Health',
  description: 'Complete a full marathon',
  status: 'active',
  due_date: '2026-12-31T00:00:00.000Z',
  created_at: '2026-01-01T00:00:00.000Z',
  updated_at: '2026-01-01T00:00:00.000Z',
}

function renderCreateModal(onClose = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return {
    ...render(
      <QueryClientProvider client={client}>
        <GoalModal onClose={onClose} />
      </QueryClientProvider>,
    ),
    onClose,
  }
}

function renderEditModal(entity = sampleGoal, onClose = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return {
    ...render(
      <QueryClientProvider client={client}>
        <GoalModal entity={entity} onClose={onClose} />
      </QueryClientProvider>,
    ),
    onClose,
  }
}

beforeEach(() => {
  createMutateAsync.mockReset()
  updateMutateAsync.mockReset()
  useCreateGoalMock.mockReturnValue(makeMutation(createMutateAsync))
  useUpdateGoalMock.mockReturnValue(makeMutation(updateMutateAsync))
  useToastStore.setState({ toasts: [] })
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('GoalModal — Create mode', () => {
  it('renders create title and focuses title input', () => {
    renderCreateModal()
    expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent('Add Goal')
    const titleInput = screen.getByLabelText(/Title/i, { selector: 'input' })
    expect(document.activeElement).toBe(titleInput)
  })

  it('shows required-field error when submitting an empty form', async () => {
    const user = userEvent.setup()
    renderCreateModal()
    await user.click(screen.getByRole('button', { name: 'Add goal' }))
    expect(screen.getByText('Title is required')).toBeInTheDocument()
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  it('clears field error once the user fixes the value', async () => {
    const user = userEvent.setup()
    renderCreateModal()
    await user.click(screen.getByRole('button', { name: 'Add goal' }))
    expect(screen.getByText('Title is required')).toBeInTheDocument()
    await user.type(screen.getByLabelText(/Title/i, { selector: 'input' }), 'New goal')
    expect(screen.queryByText('Title is required')).toBeNull()
  })

  it('shows titleTooLong error for 201-char title', async () => {
    const user = userEvent.setup()
    renderCreateModal()
    const titleInput = screen.getByLabelText(/Title/i, { selector: 'input' })
    // maxLength=200 prevents typing more than 200 chars, so we set value directly
    await user.type(titleInput, 'a'.repeat(200))
    // The input has maxLength=200, so we need to remove maxLength and type 201 chars
    // Instead: directly fire change event
    const nativeInputValueSetter = Object.getOwnPropertyDescriptor(
      window.HTMLInputElement.prototype,
      'value',
    )?.set
    nativeInputValueSetter?.call(titleInput, 'a'.repeat(201))
    titleInput.dispatchEvent(new Event('input', { bubbles: true }))
    await user.click(screen.getByRole('button', { name: 'Add goal' }))
    expect(screen.getByText('Title must be 200 characters or fewer')).toBeInTheDocument()
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  it('submits with trimmed payload, fires toast, closes dialog on success', async () => {
    createMutateAsync.mockResolvedValue({})
    const user = userEvent.setup()
    const { onClose } = renderCreateModal()
    await user.type(screen.getByLabelText(/Title/i, { selector: 'input' }), '  Run a marathon  ')
    await user.type(screen.getByLabelText(/Area/i, { selector: 'input' }), ' Health ')
    await user.click(screen.getByRole('button', { name: 'Add goal' }))
    await waitFor(() => expect(createMutateAsync).toHaveBeenCalledTimes(1))
    expect(createMutateAsync).toHaveBeenCalledWith(
      expect.objectContaining({ title: 'Run a marathon', area: 'Health' }),
    )
    expect(useToastStore.getState().toasts[0]?.message).toBe('Goal created')
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  // [F1224-700] The server refuses a goal without an area, so say which field it is.
  it('needs an area', async () => {
    createMutateAsync.mockResolvedValue({})
    const user = userEvent.setup()
    renderCreateModal()
    const area = screen.getByLabelText(/Area/i, { selector: 'input' })
    const add = screen.getByRole('button', { name: 'Add goal' })
    expect(area).toHaveAttribute('aria-required', 'true')
    expect(area).not.toHaveAttribute('aria-invalid')

    await user.type(screen.getByLabelText(/Title/i, { selector: 'input' }), 'My goal')
    await user.click(add)
    expect(screen.getByText('Area is required')).toBeInTheDocument()
    expect(area).toHaveAttribute('aria-invalid', 'true')

    await user.type(area, '   ')
    await user.click(add)
    expect(screen.getByText('Area is required')).toBeInTheDocument()
    expect(createMutateAsync).not.toHaveBeenCalled()

    await user.type(area, 'Health')
    await user.click(add)
    await waitFor(() => expect(createMutateAsync).toHaveBeenCalledTimes(1))
    cleanup()

    // Editing: clearing the area is refused too, next to the title error.
    renderEditModal()
    await user.clear(screen.getByLabelText(/Area/i, { selector: 'input' }))
    await user.clear(screen.getByLabelText(/Title/i, { selector: 'input' }))
    await user.click(screen.getByRole('button', { name: 'Save changes' }))
    expect(screen.getByText('Area is required')).toBeInTheDocument()
    expect(screen.getByText('Title is required')).toBeInTheDocument()
    expect(updateMutateAsync).not.toHaveBeenCalled()
  })

  it('shows save-failed error on 5xx and keeps dialog open', async () => {
    createMutateAsync.mockRejectedValue(new Error('500: server error'))
    const user = userEvent.setup()
    const { onClose } = renderCreateModal()
    await user.type(screen.getByLabelText(/Title/i, { selector: 'input' }), 'My goal')
    await user.type(screen.getByLabelText(/Area/i, { selector: 'input' }), 'Health') // [F1224-700]
    await user.click(screen.getByRole('button', { name: 'Add goal' }))
    await waitFor(() => {
      expect(screen.getByText('Could not save. Try again.')).toBeInTheDocument()
    })
    expect(useToastStore.getState().toasts).toHaveLength(0)
    expect(onClose).not.toHaveBeenCalled()
  })

  it('closes immediately on Cancel when form is pristine', async () => {
    const user = userEvent.setup()
    const { onClose } = renderCreateModal()
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  it('prompts window.confirm before close when form is dirty', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const user = userEvent.setup()
    const { onClose } = renderCreateModal()
    await user.type(screen.getByLabelText(/Title/i, { selector: 'input' }), 'Dirty')
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(confirmSpy).toHaveBeenCalledWith('Discard your changes?')
    expect(onClose).not.toHaveBeenCalled()

    confirmSpy.mockReturnValue(true)
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  it('renders char counter on description textarea', async () => {
    const user = userEvent.setup()
    renderCreateModal()
    const desc = screen.getByLabelText(/Description/i)
    await user.type(desc, 'hello')
    expect(screen.getByText('5 / 2000')).toBeInTheDocument()
  })

  it('returns focus to the triggering element after close (WCAG 2.4.3)', async () => {
    const trigger = document.createElement('button')
    trigger.textContent = 'Trigger'
    document.body.appendChild(trigger)
    trigger.focus()
    expect(document.activeElement).toBe(trigger)

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <GoalModal onClose={() => {}} />
      </QueryClientProvider>,
    )
    const titleInput = screen.getByLabelText(/Title/i, { selector: 'input' })
    expect(document.activeElement).toBe(titleInput)

    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(document.activeElement).toBe(trigger)
    document.body.removeChild(trigger)
  })
})

describe('GoalModal — Edit mode', () => {
  it('renders edit title and pre-fills fields from entity', () => {
    renderEditModal()
    expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent('Edit Goal')
    expect((screen.getByLabelText(/Title/i, { selector: 'input' }) as HTMLInputElement).value).toBe('Run a marathon')
    expect((screen.getByLabelText(/Area/i, { selector: 'input' }) as HTMLInputElement).value).toBe('Health')
    const statusSelect = screen.getByLabelText(/Status/i, { selector: 'select' }) as HTMLSelectElement
    expect(statusSelect.value).toBe('active')
  })

  it('submit button is disabled when form is pristine in Edit mode', () => {
    renderEditModal()
    const submitBtn = screen.getByRole('button', { name: 'Save changes' })
    expect(submitBtn).toBeDisabled()
  })

  it('submit button becomes enabled after changing a field', async () => {
    const user = userEvent.setup()
    renderEditModal()
    const titleInput = screen.getByLabelText(/Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'Updated title')
    const submitBtn = screen.getByRole('button', { name: 'Save changes' })
    expect(submitBtn).not.toBeDisabled()
  })

  it('calls useUpdateGoal on submit with entity id and updated payload', async () => {
    updateMutateAsync.mockResolvedValue({})
    const user = userEvent.setup()
    const { onClose } = renderEditModal()
    const titleInput = screen.getByLabelText(/Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'Updated marathon')
    await user.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(updateMutateAsync).toHaveBeenCalledTimes(1))
    expect(updateMutateAsync).toHaveBeenCalledWith(
      expect.objectContaining({ id: 'goal-1', title: 'Updated marathon' }),
    )
    expect(useToastStore.getState().toasts[0]?.message).toBe('Goal updated')
    await waitFor(() => expect(onClose).toHaveBeenCalled())
  })

  it('does not call createGoal in Edit mode', async () => {
    updateMutateAsync.mockResolvedValue({})
    const user = userEvent.setup()
    renderEditModal()
    const titleInput = screen.getByLabelText(/Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'Changed')
    await user.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => expect(updateMutateAsync).toHaveBeenCalled())
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  it('shows save-failed error on update 5xx', async () => {
    updateMutateAsync.mockRejectedValue(new Error('500: error'))
    const user = userEvent.setup()
    const { onClose } = renderEditModal()
    const titleInput = screen.getByLabelText(/Title/i, { selector: 'input' })
    await user.clear(titleInput)
    await user.type(titleInput, 'Changed')
    await user.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() => {
      expect(screen.getByText('Could not save. Try again.')).toBeInTheDocument()
    })
    expect(onClose).not.toHaveBeenCalled()
  })

  it('shows status select with all GoalStatus options', () => {
    renderEditModal()
    const select = screen.getByLabelText(/Status/i, { selector: 'select' }) as HTMLSelectElement
    const options = Array.from(select.options).map((o) => o.value)
    expect(options).toEqual(['active', 'completed', 'archived'])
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

/** An active ['goals'] query, so an invalidation is visible as a second GET. */
function GoalsList() {
  useQuery({ queryKey: ['goals'], queryFn: () => apiFetch('/api/goals') })
  return null
}

async function renderForDelete() {
  const onClose = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <GoalsList />
      <GoalModal entity={sampleGoal} onClose={onClose} />
    </QueryClientProvider>,
  )
  return { onClose }
}

const deletes = (calls: FetchCall[]) => calls.filter((c) => c.method === 'DELETE')
const listReads = (calls: FetchCall[]) =>
  calls.filter((c) => c.method === 'GET' && c.url.endsWith('/api/goals')).length

describe('GoalModal — delete', () => {
  afterEach(async () => {
    vi.unstubAllGlobals()
    await i18next.changeLanguage('en')
  })

  // [F1224-166]
  it('deletes goal after confirm', async () => {
    const calls = stubFetch(deleted)
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    const { onClose } = await renderForDelete()

    await user.click(screen.getByRole('button', { name: 'Delete goal' }))

    await waitFor(() => expect(onClose).toHaveBeenCalled())
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining(sampleGoal.title))
    expect(deletes(calls)).toEqual([{ method: 'DELETE', url: '/api/goals/goal-1' }])
    await waitFor(() => expect(listReads(calls)).toBe(2))
    expect(useToastStore.getState().toasts.map((t) => t.message)).toEqual(['Goal deleted'])
    expect(updateMutateAsync).not.toHaveBeenCalled()
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  // [F1224-166]
  it('cancel keeps goal', async () => {
    const calls = stubFetch(deleted)
    vi.spyOn(window, 'confirm').mockReturnValue(false)
    const user = userEvent.setup()
    const { onClose } = await renderForDelete()

    await user.click(screen.getByRole('button', { name: 'Delete goal' }))

    expect(deletes(calls)).toEqual([])
    expect(onClose).not.toHaveBeenCalled()
    expect(updateMutateAsync).not.toHaveBeenCalled()
    expect(createMutateAsync).not.toHaveBeenCalled()
  })

  // [F1224-166]
  it('shows blocked message', async () => {
    await i18next.changeLanguage('zh-TW')
    stubFetch(rejected(409, 'goal has projects'))
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    const { onClose } = await renderForDelete()

    await user.click(screen.getByRole('button', { name: '刪除目標' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      '這個目標底下還有專案，請先把專案改掛其他目標（或清除關聯）再刪。', // [F1224-645]
    )
    expect(screen.getByRole('dialog')).toHaveAttribute('open')
    expect(onClose).not.toHaveBeenCalled()
  })

  // [F1224-166]
  it('hides delete in create mode', () => {
    renderCreateModal()
    expect(screen.queryByRole('button', { name: 'Delete goal' })).toBeNull()
  })

  // [F1224-166]
  it('disables actions while deleting', async () => {
    const calls = stubFetch(never)
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    await renderForDelete()
    await user.type(screen.getByLabelText(/Title/i, { selector: 'input' }), '!')
    const save = screen.getByRole('button', { name: 'Save changes' })
    const remove = screen.getByRole('button', { name: 'Delete goal' })
    expect(save).toBeEnabled()

    await user.click(remove)

    await waitFor(() => expect(remove).toBeDisabled())
    expect(save).toBeDisabled()
    await user.click(remove)
    expect(deletes(calls)).toHaveLength(1)
    expect(updateMutateAsync).not.toHaveBeenCalled()
  })

  // [F1224-166]
  it('disables delete while saving', async () => {
    useUpdateGoalMock.mockReturnValue(makeMutation(updateMutateAsync, true))
    stubFetch(deleted)
    await renderForDelete()
    expect(screen.getByRole('button', { name: 'Delete goal' })).toBeDisabled()
  })

  // [F1224-166]
  it('refetches after failed delete', async () => {
    await i18next.changeLanguage('zh-TW')
    const calls = stubFetch(rejected(404, 'goal not found'))
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const user = userEvent.setup()
    const { onClose } = await renderForDelete()
    await waitFor(() => expect(listReads(calls)).toBe(1))

    await user.click(screen.getByRole('button', { name: '刪除目標' }))

    // [F1224-643] A 404 means it is already gone: say so and close.
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(useToastStore.getState().toasts.map(({ type, message }) => ({ type, message }))).toEqual([
      { type: 'info', message: '這筆資料已經不存在。' },
    ])
    await waitFor(() => expect(listReads(calls)).toBe(2))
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

// [F1224-643] Nothing to retry when the goal is already gone.
describe('GoalModal — delete something already gone', () => {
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
    render(<h2 id="gtd-goals-heading" tabIndex={-1}>Goals</h2>)
    const heading = screen.getByRole('heading', { name: 'Goals' })
    const { onClose } = await renderForDelete()
    await user.click(screen.getByRole('button', { name: 'Delete goal' }))
    return { onClose, heading }
  }

  const toasts = () => useToastStore.getState().toasts.map(({ type, message }) => ({ type, message }))

  // [F1224-643] [F1224-644]
  it('closes when the item is already gone', async () => {
    const { onClose, heading } = await deleteWith(404)

    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(toasts()).toEqual([{ type: 'info', message: 'It no longer exists.' }])
    expect(screen.queryByText(/Try again/)).toBeNull()
    await waitFor(() => expect(document.activeElement).toBe(heading))
  })

  // [F1224-643] Control: any other failure stays in the dialog.
  it('stays open when the delete fails for another reason', async () => {
    const { onClose, heading } = await deleteWith(500)

    expect(await screen.findByRole('alert')).toHaveTextContent('Could not delete. Try again.')
    await twoFrames()
    expect(onClose).not.toHaveBeenCalled()
    expect(toasts()).toEqual([])
    expect(document.activeElement).not.toBe(heading)
  })
})

// [F1224-646]
describe('GoalModal — focus after a slow failure', () => {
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
    await renderForDelete()
    const remove = screen.getByRole('button', { name: 'Delete goal' })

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
    useUpdateGoalMock.mockImplementation(() => mutation)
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
