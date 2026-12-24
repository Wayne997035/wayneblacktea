import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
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
})
