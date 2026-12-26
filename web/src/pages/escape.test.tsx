// [F1224-769] Chrome closes a dialog on the second Escape in a row even when `cancel`
// was prevented, so every dialog that keeps typed work also stops the key itself.
import type { ReactElement } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { QuickAddModal } from '../components/gtd/QuickAddModal'
import { DecisionCreateModal } from '../components/decisions/DecisionCreateModal'
import { GoalModal } from '../components/goals/GoalModal'
import { ProjectModal } from '../components/projects/ProjectModal'
import { VisionPage } from './VisionPage'

const none = () => {}
const dialogs: [string, ReactElement, RegExp][] = [
  ['task', <QuickAddModal projects={[]} onClose={none} />, /Task title/],
  ['goal', <GoalModal onClose={none} />, /^Title/],
  ['project', <ProjectModal goals={[]} onClose={none} />, /^Title/],
  ['decision', <DecisionCreateModal projects={[]} onClose={none} />, /^Title/],
  ['vision', <VisionPage />, /^Title/],
]

beforeEach(() => {
  vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('[]'))))
})

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('Escape in a dialog with typed work', () => {
  it.each(dialogs)('asks every time and keeps the dialog: %s', async (name, ui, label) => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>{ui}</MemoryRouter>
      </QueryClientProvider>,
    )
    if (name === 'vision') await userEvent.click(screen.getByRole('button', { name: 'Create new vision item' }))
    const field = screen.getByLabelText(label)
    const dialog = screen.getByRole('dialog')
    const escape = (init: KeyboardEventInit = {}) => fireEvent.keyDown(field, { key: 'Escape', ...init })
    const cancel = () => fireEvent(dialog, new Event('cancel', { cancelable: true }))

    // Nothing typed: the browser may close it.
    expect(escape()).toBe(true)
    expect(cancel()).toBe(true)
    expect(confirm).not.toHaveBeenCalled()

    fireEvent.change(field, { target: { value: 'half a thought' } })
    expect(escape()).toBe(false)
    expect(escape()).toBe(false)
    expect(cancel()).toBe(false)
    expect(confirm).toHaveBeenCalledTimes(3)
    expect(dialog).toHaveAttribute('open')

    // An Escape that only ends an input-method composition is left alone.
    expect(escape({ isComposing: true })).toBe(true)
    expect(confirm).toHaveBeenCalledTimes(3)

    confirm.mockReturnValue(true)
    escape()
    expect(dialog).not.toHaveAttribute('open')
  })
})
