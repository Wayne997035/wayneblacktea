import { describe, it, expect, vi, afterEach } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { QuickAddModal } from './QuickAddModal'

afterEach(() => {
  vi.restoreAllMocks()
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
