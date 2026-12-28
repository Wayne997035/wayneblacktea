import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { WorkspacePage } from './WorkspacePage'
import en from '../i18n/en.json'

const BODIES: Record<string, unknown> = {
  '/api/workspace/repos': [],
  '/api/workspace/settings': { model_preference: 'claude-sonnet-4-6' },
  '/api/sessions': [],
  '/api/attention/mutes': { mutes: [] },
}

beforeEach(() => {
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL) => Promise.resolve(new Response(JSON.stringify(BODIES[String(input)])))),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('WorkspacePage', () => {
  // [F1224-488]
  it('places the reminders between the model settings and the devices', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <WorkspacePage />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    const model = screen.getByRole('region', { name: en.workspace.settings.title })
    const reminders = screen.getByRole('region', { name: en.notice.settings.title })
    const devices = screen.getByRole('region', { name: en.devices.title })
    expect(model.compareDocumentPosition(reminders) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(reminders.compareDocumentPosition(devices) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  })

  // [F1224-760]
  it('a failed read is not an empty list', async () => {
    let failing = true
    const calls: string[] = []
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL) => {
        const path = String(input)
        calls.push(path)
        if (path !== '/api/workspace/repos') return Promise.resolve(new Response(JSON.stringify(BODIES[path])))
        return Promise.resolve(
          failing
            ? new Response('boom', { status: 500 })
            : new Response(JSON.stringify([{ id: 'r1', name: 'read-repo', status: 'active' }])),
        )
      }),
    )
    const reads = () => calls.filter((c) => c === '/api/workspace/repos').length
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const user = userEvent.setup()
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <WorkspacePage />
        </MemoryRouter>
      </QueryClientProvider>,
    )

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load')
    expect(screen.queryByText(en.workspace.noRepos)).toBeNull()
    // One block, not the old one beside the new one.
    expect(screen.getAllByText('Failed to load')).toHaveLength(1)
    const before = reads()
    failing = false
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('read-repo')).toBeInTheDocument()
    expect(reads()).toBe(before + 1)

    failing = true
    await act(() => client.refetchQueries())
    // The query tells the screen a tick later; assert on what is drawn after that.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)))
    expect(client.getQueryState(['workspace', 'repos'])?.status).toBe('error')
    expect(screen.getByText('read-repo')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
