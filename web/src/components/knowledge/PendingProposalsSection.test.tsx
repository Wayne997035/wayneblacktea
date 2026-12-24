// [F1224-164] A batch result updates each row with its own outcome.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { PendingProposalsSection } from './PendingProposalsSection'
import { useToastStore } from '../../stores/toastStore'

const TITLES = ['alpha', 'beta', 'gamma']

const pending = TITLES.map((title, i) => ({
  id: `p${i + 1}`,
  type: 'concept',
  status: 'pending',
  payload: { title, content: 'body', tags: [] },
  proposed_by: null,
  created_at: '2026-01-01T00:00:00Z',
  resolved_at: null,
}))

let batchResponse: unknown = {}
const batchBodies: unknown[] = []

beforeEach(() => {
  batchBodies.length = 0
  useToastStore.setState({ toasts: [] })
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init?: RequestInit) => {
      if (init?.method === 'POST' && url.endsWith('/api/proposals/confirm-batch')) {
        batchBodies.push(JSON.parse(String(init.body)))
        return Promise.resolve(new Response(JSON.stringify(batchResponse), { status: 200 }))
      }
      // The list keeps every row, so a card stays on screen after the refetch.
      return Promise.resolve(new Response(JSON.stringify(pending), { status: 200 }))
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
})

async function runBatch(action: 'accept' | 'reject', response: unknown) {
  batchResponse = response
  const user = userEvent.setup()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <PendingProposalsSection />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  for (const title of TITLES) {
    await user.click(await screen.findByRole('checkbox', { name: `Select proposal: ${title}` }))
  }
  const verb = action === 'accept' ? 'Accept' : 'Reject'
  const button = screen.getByRole('button', { name: `${verb} 3` })
  await user.click(button)
  // The sticky bar is gone or recounted once the response has been applied.
  await waitFor(() => expect(screen.queryByRole('button', { name: `${verb} 3` })).toBeNull())
  expect(batchBodies).toEqual([{ ids: ['p1', 'p2', 'p3'], action }])
}

const card = (title: string) => within(screen.getByRole('article', { name: title }))
const checkbox = (title: string) =>
  screen.queryByRole('checkbox', { name: `Select proposal: ${title}` })
const toasts = () => useToastStore.getState().toasts.map(({ type, message }) => ({ type, message }))

const partial = {
  results: [
    { id: 'p1', ok: true },
    { id: 'p2', ok: false, error: 'vague' },
    { id: 'p3', ok: true },
  ],
}

describe('PendingProposalsSection batch results', () => {
  // [F1224-164]
  it('partial batch accept', async () => {
    await runBatch('accept', partial)

    expect(card('alpha').getByText('Accepted')).toBeInTheDocument()
    expect(card('gamma').getByText('Accepted')).toBeInTheDocument()
    expect(card('beta').queryByText('Accepted')).toBeNull()
    expect(checkbox('beta')).toBeChecked()
    expect(toasts()).toEqual([
      { type: 'success', message: '2 proposals accepted' },
      { type: 'error', message: '1 proposals failed: vague' },
    ])
  })

  // [F1224-164]
  it('partial batch reject', async () => {
    await runBatch('reject', partial)

    expect(card('alpha').getByText('Rejected')).toBeInTheDocument()
    expect(card('gamma').getByText('Rejected')).toBeInTheDocument()
    expect(card('beta').queryByText('Rejected')).toBeNull()
    expect(checkbox('beta')).toBeChecked()
    expect(toasts()).toEqual([
      { type: 'info', message: '2 proposals rejected' },
      { type: 'error', message: '1 proposals failed: vague' },
    ])
  })

  // [F1224-164]
  it('all rows fail', async () => {
    batchResponse = { results: ['p1', 'p2', 'p3'].map((id) => ({ id, ok: false })) }
    const user = userEvent.setup()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <PendingProposalsSection />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    for (const title of TITLES) {
      await user.click(await screen.findByRole('checkbox', { name: `Select proposal: ${title}` }))
    }
    await user.click(screen.getByRole('button', { name: 'Accept 3' }))

    await waitFor(() => expect(toasts().length).toBeGreaterThan(0))
    expect(toasts()).toEqual([{ type: 'error', message: '3 proposals failed: An error occurred' }])
    for (const title of TITLES) expect(checkbox(title)).toBeChecked()
  })

  // [F1224-164]
  it('skipped row', async () => {
    await runBatch('accept', {
      results: [
        { id: 'p1', ok: true },
        { id: 'p2', ok: false, skipped: true },
        { id: 'p3', ok: true },
      ],
    })

    expect(card('beta').queryByText('Accepted')).toBeNull()
    expect(checkbox('beta')).not.toBeChecked()
    expect(toasts()).toEqual([{ type: 'success', message: '2 proposals accepted' }])
  })

  // [F1224-164]
  it('missing results', async () => {
    await runBatch('accept', {})

    for (const title of TITLES) {
      expect(card(title).queryByText('Accepted')).toBeNull()
      expect(checkbox(title)).not.toBeChecked()
    }
    expect(toasts()).toEqual([])
  })
})

const row = (id: string, type: string, payload: Record<string, unknown>) => ({
  id,
  type,
  status: 'pending',
  payload,
  proposed_by: null,
  created_at: '2026-01-01T00:00:00Z',
  resolved_at: null,
})

function serve(rows: unknown[]) {
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init?: RequestInit) => {
      if (init?.method === 'POST') {
        if (url.endsWith('/api/proposals/confirm-batch')) batchBodies.push(JSON.parse(String(init.body)))
        return Promise.resolve(new Response(JSON.stringify({ results: [] }), { status: 200 }))
      }
      return Promise.resolve(new Response(JSON.stringify(rows), { status: 200 }))
    }),
  )
}

function renderSection() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <PendingProposalsSection />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

// A group is its heading button plus the cards beside it.
const group = (heading: RegExp) => {
  const button = screen.getByRole('button', { name: heading })
  return { button, cards: within(button.parentElement as HTMLElement) }
}

const mixed = [
  row('k1', 'brand_new', { title: 'new kind' }),
  row('k2', 'playbook', { trigger_pattern: 'when it breaks', action_template: 'read the log' }),
  row('k3', 'decision', { title: 'a decision', decision: 'use X' }),
  row('k4', 'constructor', { title: 'odd kind' }),
]

// [F1224-332] Playbooks have their own group; types this build does not know share "Other".
describe('PendingProposalsSection groups', () => {
  // [F1224-332]
  it('lists playbooks after decisions and unknown types last', async () => {
    serve(mixed)
    renderSection()
    await screen.findByRole('article', { name: 'when it breaks' })

    const headings = screen
      .getAllByRole('button', { expanded: true })
      .map((b) => b.textContent)
      .filter(Boolean)
    expect(headings).toEqual(['Decisions1', 'Playbooks1', 'Other2'])
    expect(group(/^Playbooks/).cards.getByRole('article', { name: 'when it breaks' })).toBeInTheDocument()
    expect(group(/^Other/).cards.getByRole('article', { name: 'new kind' })).toBeInTheDocument()
    expect(group(/^Other/).cards.getByRole('article', { name: 'odd kind' })).toBeInTheDocument()
  })

  // [F1224-332]
  it('collapses the playbook and other groups', async () => {
    serve(mixed)
    renderSection()
    const user = userEvent.setup()
    await screen.findByRole('article', { name: 'when it breaks' })

    await user.click(group(/^Playbooks/).button)
    expect(group(/^Playbooks/).button).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('article', { name: 'when it breaks' })).toBeNull()
    expect(screen.getByRole('article', { name: 'new kind' })).toBeInTheDocument()

    await user.click(group(/^Other/).button)
    expect(screen.queryByRole('article', { name: 'new kind' })).toBeNull()

    await user.click(group(/^Other/).button)
    expect(screen.getByRole('article', { name: 'new kind' })).toBeInTheDocument()
  })

  // [F1224-332]
  it('select all then batch accept sends the playbook and unknown rows', async () => {
    serve(mixed)
    renderSection()
    const user = userEvent.setup()
    await screen.findByRole('article', { name: 'when it breaks' })

    await user.click(screen.getByRole('checkbox', { name: 'Select all proposals' }))
    await user.click(screen.getByRole('button', { name: 'Accept 4' }))

    await waitFor(() =>
      expect(batchBodies).toEqual([{ ids: ['k1', 'k2', 'k3', 'k4'], action: 'accept' }]),
    )
  })
})

const five = [1, 2, 3, 4, 5].map((n) => row(`f${n}`, 'task', { title: `task ${n}` }))

// [F1224-335] The heading, the toast and the batch dialog speak of proposals, not concepts.
describe('PendingProposalsSection wording', () => {
  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  // [F1224-335]
  it.each([
    ['en', 'PENDING PROPOSALS', 'Proposal accepted', 'Accept'],
    ['zh-TW', '待審提案', '提案已接受', '接受'],
  ])('heading and accept toast in %s', async (lng, heading, toast, accept) => {
    await i18next.changeLanguage(lng)
    serve([five[0]])
    renderSection()
    const user = userEvent.setup()
    const card = await screen.findByRole('article', { name: 'task 1' })
    expect(screen.getByRole('heading', { level: 2 })).toHaveTextContent(heading)

    await user.click(within(card).getByRole('button', { name: accept }))

    await waitFor(() => expect(toasts()).toEqual([{ type: 'success', message: toast }]))
  })

  // [F1224-341]
  it('toolbar and source summary are Chinese in zh-TW', async () => {
    await i18next.changeLanguage('zh-TW')
    serve(five)
    renderSection()
    await screen.findByRole('article', { name: 'task 1' })
    expect(screen.getByRole('tablist', { name: '提案狀態分頁' })).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: '選取全部提案' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '所有概念' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '所有代理提案' })).toBeInTheDocument()
  })

  // [F1224-335]
  it.each([
    ['en', 'Accept 5', 'Accept 5 proposals?', 'All selected proposals will be accepted and created.', 'Accept all'],
    ['en', 'Reject 5', 'Reject 5 proposals?', 'All selected proposals will be permanently rejected.', 'Reject all'],
    ['zh-TW', 'Accept 5', '接受 5 筆提案?', '選取的提案會全部接受並建立資料。', '全部接受'],
    ['zh-TW', 'Reject 5', '拒絕 5 筆提案?', '選取的提案會全部拒絕,無法復原。', '全部拒絕'],
  ])('batch dialog in %s after %s', async (lng, barButton, title, desc, confirm) => {
    await i18next.changeLanguage(lng)
    serve(five)
    renderSection()
    const user = userEvent.setup()
    await screen.findByRole('article', { name: 'task 1' })
    // [F1224-341] The toolbar is translated, so its names come from the locale files.
    const barKey = barButton === 'Accept 5' ? 'knowledge.proposals.acceptCount' : 'knowledge.proposals.rejectCount'
    await user.click(screen.getByRole('checkbox', { name: i18next.t('knowledge.proposals.selectAllAria') }))
    await user.click(screen.getByRole('button', { name: i18next.t(barKey, { count: 5 }) }))

    const dialog = document.querySelector('dialog[open]') as HTMLElement
    expect(dialog.querySelector('h3')?.textContent).toBe(title)
    expect(dialog.querySelector('p')?.textContent).toBe(desc)
    expect(within(dialog).getByRole('button', { name: confirm })).toBeInTheDocument()
    expect(dialog.textContent).not.toMatch(/learning queue|學習佇列/)
  })
})
