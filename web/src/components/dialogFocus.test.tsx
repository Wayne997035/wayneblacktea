import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactElement } from 'react'
import { DecisionCreateModal } from './decisions/DecisionCreateModal'
import { GoalModal } from './goals/GoalModal'
import { ProjectModal } from './projects/ProjectModal'

afterEach(() => {
  vi.restoreAllMocks()
})

// [F1224-701] A browser's showModal() moves the focus to the first control, the
// close button, after React's autoFocus has run; jsdom's stand-in never moves it.
describe('a form dialog opens on its title field', () => {
  it.each<[string, (onClose: () => void) => ReactElement]>([
    ['goal', (onClose) => <GoalModal onClose={onClose} />],
    ['project', (onClose) => <ProjectModal goals={[]} onClose={onClose} />],
    ['decision', (onClose) => <DecisionCreateModal projects={[]} onClose={onClose} />],
  ])('%s', (_name, modal) => {
    vi.spyOn(HTMLDialogElement.prototype, 'showModal').mockImplementation(function (this: HTMLDialogElement) {
      if (this.hasAttribute('open')) return
      this.setAttribute('open', '')
      this.querySelector('button')?.focus()
    })
    const client = new QueryClient()
    const ui = () => <QueryClientProvider client={client}>{modal(vi.fn())}</QueryClientProvider>
    const { rerender } = render(ui())
    expect(screen.getAllByRole('textbox')[0]).toHaveFocus()

    // A parent that redraws passes a new onClose; the person typing is left alone.
    const second = screen.getAllByRole('textbox')[1]
    second.focus()
    rerender(ui())
    expect(second).toHaveFocus()
  })
})
