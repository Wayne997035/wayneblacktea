import { describe, it, expect, vi, afterEach } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { QuickAddModal } from './QuickAddModal'
import type { Project } from '../../types/api'

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

// jsdom's showModal stand-in never moves the focus. A browser moves it to the first
// control of the dialog (the close button), and does nothing when it is already open.
function focusLikeABrowser() {
  vi.spyOn(HTMLDialogElement.prototype, 'showModal').mockImplementation(function (
    this: HTMLDialogElement,
  ) {
    if (this.hasAttribute('open')) return
    this.setAttribute('open', '')
    this.querySelector('button')?.focus()
  })
}

describe('QuickAddModal', () => {
  // [F1224-701]
  it('gives the focus back to its opener', () => {
    focusLikeABrowser()
    const opener = document.body.appendChild(document.createElement('button'))
    opener.focus()
    const client = new QueryClient()
    const modal = (onClose: () => void) => (
      <QueryClientProvider client={client}>
        <QuickAddModal projects={[]} onClose={onClose} />
      </QueryClientProvider>
    )
    const { rerender } = render(modal(vi.fn()))

    expect(screen.getByLabelText('Task title')).toHaveFocus()

    // A parent that redraws passes a new onClose; the person typing is left alone.
    const description = screen.getByLabelText(/Description/)
    description.focus()
    const onClose = vi.fn()
    rerender(modal(onClose))
    expect(description).toHaveFocus()

    act(() => screen.getByRole<HTMLDialogElement>('dialog').close())
    expect(onClose).toHaveBeenCalledTimes(1)
    expect(opener).toHaveFocus()
    opener.remove()
  })
})

const project: Project = {
  id: 'p1',
  name: 'demo',
  title: 'Demo project',
  status: 'active',
  area: 'engineering',
  priority: 3,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}

function renderModal() {
  const onClose = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <QueryClientProvider client={client}>
      <QuickAddModal projects={[project]} onClose={onClose} />
    </QueryClientProvider>,
  )
  return { onClose, unmount: view.unmount, dialog: screen.getByRole<HTMLDialogElement>('dialog') }
}

// The four ways out. Escape reaches the page as a cancelable `cancel` event on the dialog;
// jsdom does not close the dialog by itself, so the answer is whether it was stopped.
const WAYS: [string, (dialog: HTMLDialogElement) => boolean | void][] = [
  ['Escape', (dialog) => fireEvent(dialog, new Event('cancel', { cancelable: true }))],
  ['the backdrop', (dialog) => { fireEvent.click(dialog) }],
  ['the close button', () => { fireEvent.click(screen.getByRole('button', { name: 'Close' })) }],
  ['Cancel', () => { fireEvent.click(screen.getByRole('button', { name: 'Cancel' })) }],
]

const titleField = () => screen.getByLabelText('Task title')
const type = (field: HTMLElement, value: string) => fireEvent.change(field, { target: { value } })

describe('QuickAddModal keeps what was typed', () => {
  // [F1224-762]
  it.each(WAYS)('asks before throwing away what was typed: %s', (way, leave) => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)

    const empty = renderModal()
    const notStopped = leave(empty.dialog)
    expect(confirm).not.toHaveBeenCalled()
    if (way === 'Escape') expect(notStopped).toBe(true)
    else expect(empty.onClose).toHaveBeenCalledTimes(1)
    empty.unmount()

    const typed = renderModal()
    type(titleField(), 'half a thought')
    const stopped = leave(typed.dialog)
    expect(confirm).toHaveBeenCalledTimes(1)
    expect(confirm).toHaveBeenCalledWith('Discard your changes?')
    if (way === 'Escape') expect(stopped).toBe(false)
    expect(typed.onClose).not.toHaveBeenCalled()
    expect(typed.dialog).toHaveAttribute('open')
    expect(titleField()).toHaveValue('half a thought')

    confirm.mockReturnValue(true)
    leave(typed.dialog)
    expect(typed.onClose).toHaveBeenCalledTimes(1)
  })

  // [F1224-762] A browser stops honouring a prevented `cancel` when Escape is pressed again
  // with nothing in between, so the key itself is stopped and no `cancel` follows.
  it('asks before throwing away what was typed: every time Escape is pressed', () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const { onClose, dialog } = renderModal()
    const escape = (init: KeyboardEventInit = {}) => fireEvent.keyDown(titleField(), { key: 'Escape', ...init })

    expect(escape()).toBe(true)
    expect(confirm).not.toHaveBeenCalled()

    type(titleField(), 'half a thought')
    expect(escape()).toBe(false)
    expect(escape()).toBe(false)
    expect(confirm).toHaveBeenCalledTimes(2)
    expect(onClose).not.toHaveBeenCalled()
    expect(dialog).toHaveAttribute('open')

    // Control: Escape that only ends an input-method composition is left alone.
    expect(escape({ isComposing: true })).toBe(true)
    expect(confirm).toHaveBeenCalledTimes(2)

    confirm.mockReturnValue(true)
    escape()
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  // [F1224-762] Any one field is enough; the priority counts only when it is not the default.
  it.each([
    ['the title', () => type(titleField(), 'x')],
    ['the description', () => type(screen.getByLabelText(/Description/), 'x')],
    ['the project', () => type(screen.getByLabelText(/Project/), 'p1')],
    ['the due date', () => type(screen.getByLabelText(/Due date/i), '2026-06-01')],
    ['the priority', () => { fireEvent.click(screen.getByRole('button', { name: '1' })) }],
  ])('asks before throwing away what was typed: only %s', (_name, fill) => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const { onClose } = renderModal()
    fill()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(confirm).toHaveBeenCalledTimes(1)
    expect(onClose).not.toHaveBeenCalled()
  })

  // [F1224-762]
  it('asks before throwing away what was typed: not after the priority is put back, nor after a save', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const back = renderModal()
    fireEvent.click(screen.getByRole('button', { name: '5' }))
    fireEvent.click(screen.getByRole('button', { name: '3' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(back.onClose).toHaveBeenCalledTimes(1)
    back.unmount()

    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('{"id":"t1"}', { status: 201 }))))
    const saved = renderModal()
    type(titleField(), 'keep me')
    fireEvent.click(screen.getByRole('button', { name: 'Add Task' }))
    await waitFor(() => expect(saved.onClose).toHaveBeenCalledTimes(1))
    expect(confirm).not.toHaveBeenCalled()
  })
})

describe('QuickAddModal when a save fails', () => {
  // [F1224-762]
  it.each([
    [500, 'Could not save. Try again.'],
    [429, 'Too many requests. Try again in a moment.'],
    [400, 'Some fields are invalid.'],
  ])('says what went wrong with a save: %i', async (status, message) => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('server detail', { status }))))
    const { onClose } = renderModal()
    type(titleField(), 'keep me')
    type(screen.getByLabelText(/Description/), 'and me')
    fireEvent.click(screen.getByRole('button', { name: 'Add Task' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    expect(screen.queryByText(/server detail/)).toBeNull()
    expect(titleField()).toHaveValue('keep me')
    expect(screen.getByLabelText(/Description/)).toHaveValue('and me')
    expect(onClose).not.toHaveBeenCalled()
  })
})
