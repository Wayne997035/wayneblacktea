// [F1224-760] A read that failed is not a calendar with nothing on it.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { CalendarPage } from './CalendarPage'
import en from '../i18n/en.json'

let failing: boolean
let reads: number

beforeEach(() => {
  failing = true
  reads = 0
  vi.stubGlobal(
    'fetch',
    vi.fn(() => {
      reads++
      if (failing) return Promise.resolve(new Response('boom', { status: 500 }))
      const event = { kind: 'decision', occurred_at: new Date().toISOString(), ref_id: 'e1', title: 'read event', repo_name: 'read-repo' }
      return Promise.resolve(new Response(JSON.stringify({ events: [event] })))
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
})

// What each view puts on screen once it has something to show.
const VIEWS = [
  { view: en.calendar.controls.viewMonth, drawn: () => screen.queryByRole('grid') },
  { view: en.calendar.controls.viewWeek, drawn: () => screen.queryByTestId('calendar-week-list') },
  { view: en.calendar.controls.viewYear, drawn: () => screen.queryByRole('grid') },
]

describe('CalendarPage when a read fails', () => {
  // [F1224-760]
  it.each(VIEWS)('a failed read is not an empty list: $view view', async ({ view, drawn }) => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <CalendarPage />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await user.click(screen.getByRole('button', { name: view }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load')
    expect(drawn()).toBeNull()
    expect(screen.queryByText(en.calendar.empty.noEvents)).toBeNull()
    expect(screen.queryByText(en.calendar.errors.loadFailed)).toBeNull()
    const before = reads
    failing = false
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    // The repo filter is built from the events that were read.
    expect(await screen.findByRole('option', { name: 'read-repo' })).toBeInTheDocument()
    expect(drawn()).not.toBeNull()
    expect(reads).toBe(before + 1)

    failing = true
    await act(() => client.refetchQueries())
    // The query tells the screen a tick later; assert on what is drawn after that.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
    expect(client.getQueryCache().getAll().some((q) => q.state.status === 'error')).toBe(true)
    expect(screen.getByRole('option', { name: 'read-repo' })).toBeInTheDocument()
    expect(drawn()).not.toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
