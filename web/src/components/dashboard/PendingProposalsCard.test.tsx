// [F1224-333] The dashboard card survives a type it does not know.
import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { PendingProposalsCard } from './PendingProposalsCard'

const rows = ['brand_new', 'playbook', 'task'].map((type, i) => ({
  id: `p${i + 1}`,
  type,
  status: 'pending',
  payload: {},
  proposed_by: null,
  created_at: '2026-01-01T00:00:00Z',
  resolved_at: null,
}))

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('PendingProposalsCard types', () => {
  // [F1224-333]
  it('shows the count and a named, styled chip for unknown and playbook rows', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.resolve(new Response(JSON.stringify(rows), { status: 200 }))),
    )
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <PendingProposalsCard onClick={() => {}} />
      </QueryClientProvider>,
    )
    const card = await screen.findByRole('button', { name: 'Pending proposals: 3 awaiting review' })

    expect(within(card).getByLabelText('3 pending proposals')).toHaveTextContent('3')
    expect(within(card).getByText('Other')).toHaveStyle({
      background: 'var(--color-bg-hover)',
      color: 'var(--color-text-muted)',
    })
    expect(within(card).getByText('Playbook')).toHaveStyle({
      background: 'var(--color-accent-purple-bg)',
      color: 'var(--color-accent-purple)',
    })
    expect(within(card).getByText('Task')).toHaveStyle({ color: 'var(--color-warning)' })
  })
})
