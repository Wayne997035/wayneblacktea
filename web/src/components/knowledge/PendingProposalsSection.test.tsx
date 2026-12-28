// [F1224-164] A batch result updates each row with its own outcome.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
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

// [F1224-754] The section adds a toast three seconds after a card is handled. On a slow
// machine that is in the middle of a later test, so each test takes its timers with it.
const timers: ReturnType<typeof setTimeout>[] = []

beforeEach(() => {
  const realSetTimeout = globalThis.setTimeout
  vi.stubGlobal('setTimeout', (...args: Parameters<typeof realSetTimeout>) => {
    const id = realSetTimeout(...args)
    timers.push(id)
    return id
  })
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
  timers.splice(0).forEach((id) => clearTimeout(id))
  vi.unstubAllGlobals()
})

async function runBatch(action: 'accept' | 'reject', response: unknown) {
  batchResponse = response
  const user = userEvent.setup()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/knowledge?status=pending']}>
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
  screen.queryByRole('checkbox', { name: i18next.t('knowledge.proposals.selectOne', { title }) })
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
      { type: 'error', message: '1 not processed and still selected. Invalid content or a server problem: 1.' },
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
      { type: 'error', message: '1 not processed and still selected. Invalid content or a server problem: 1.' },
    ])
  })

  // [F1224-164]
  it('all rows fail', async () => {
    batchResponse = { results: ['p1', 'p2', 'p3'].map((id) => ({ id, ok: false })) }
    const user = userEvent.setup()
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={['/knowledge?status=pending']}>
          <PendingProposalsSection />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    for (const title of TITLES) {
      await user.click(await screen.findByRole('checkbox', { name: `Select proposal: ${title}` }))
    }
    await user.click(screen.getByRole('button', { name: 'Accept 3' }))

    await waitFor(() => expect(toasts().length).toBeGreaterThan(0))
    expect(toasts()).toEqual([
      { type: 'error', message: '3 not processed and still selected. Invalid content or a server problem: 3.' },
    ])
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
    // [F1224-642] Skipped rows are reported too.
    expect(toasts()).toEqual([
      { type: 'success', message: '2 proposals accepted' },
      { type: 'info', message: '1 already handled elsewhere.' },
    ])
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
      <MemoryRouter initialEntries={['/knowledge?status=pending']}>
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

    // [F1224-751] The section's own title button is expanded too.
    const headings = screen
      .getAllByRole('button', { expanded: true })
      .filter((b) => !b.closest('h2'))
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
    ['en', 'Accept 5', 'Accept 5 proposals?', 'All selected proposals will be accepted and take effect.', 'Accept all'],
    ['en', 'Reject 5', 'Reject 5 proposals?', 'All selected proposals will be permanently rejected.', 'Reject all'],
    // [F1224-645]
    ['zh-TW', 'Accept 5', '接受 5 筆提案？', '選取的提案會全部接受並生效。', '全部接受'],
    ['zh-TW', 'Reject 5', '拒絕 5 筆提案？', '選取的提案會全部拒絕，無法復原。', '全部拒絕'],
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

// Answers the list with `rows` and every batch POST with `response`.
function serveBatch(rows: unknown[], response: unknown) {
  vi.stubGlobal(
    'fetch',
    vi.fn((_url: string, init?: RequestInit) =>
      Promise.resolve(new Response(JSON.stringify(init?.method === 'POST' ? response : rows), { status: 200 })),
    ),
  )
}

async function acceptAll(count: number) {
  renderSection()
  const user = userEvent.setup()
  await screen.findByRole('article', { name: 'task 1' })
  await user.click(screen.getByRole('checkbox', { name: i18next.t('knowledge.proposals.selectAllAria') }))
  await user.click(screen.getByRole('button', { name: i18next.t('knowledge.proposals.acceptCount', { count }) }))
  return user
}

// [F1224-642] Every reason is told in the interface language; skipped rows are mentioned.
describe('PendingProposalsSection batch failure reasons', () => {
  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  // [F1224-642] [F1224-645]
  it.each([
    [
      'en',
      'Accept all',
      '4 not processed and still selected. Project name already in use: 2. Its goal no longer exists: 1. Invalid content or a server problem: 1.',
    ],
    [
      'zh-TW',
      '全部接受',
      '4 筆沒有處理，仍保持勾選。專案名稱已經有人用：2 筆。對應的目標已經不存在：1 筆。內容不合格或系統忙碌：1 筆。',
    ],
  ])('tells why each row failed in %s', async (lng, confirm, message) => {
    await i18next.changeLanguage(lng)
    const failed = (id: string, error: string) => ({ id, ok: false, error })
    // Out of display order on purpose: the message has its own fixed order.
    serveBatch(five, {
      results: [
        failed('f1', 'internal error'),
        failed('f2', 'goal not found'),
        failed('f3', 'project name already exists'),
        failed('f4', 'project name already exists'),
        { id: 'f5', ok: true },
      ],
    })
    const user = await acceptAll(5)
    await user.click(screen.getByRole('button', { name: confirm }))

    await waitFor(() => expect(toasts().filter((x) => x.type === 'error')).toHaveLength(1))
    const [error] = toasts().filter((x) => x.type === 'error')
    expect(error.message).toBe(message)
    expect(error.message).not.toContain('internal error')
    expect(error.message).not.toContain('already exists')
    for (const n of [1, 2, 3, 4]) expect(checkbox(`task ${n}`)).toBeChecked()
  })

  // [F1224-642]
  it('says when rows were already handled', async () => {
    serveBatch(five.slice(0, 2), {
      results: ['f1', 'f2'].map((id) => ({ id, ok: false, skipped: true, error: 'not found or already resolved' })),
    })
    await acceptAll(2)

    await waitFor(() => expect(toasts()).toEqual([{ type: 'info', message: '2 already handled elsewhere.' }]))
  })
})

const suggestion = (id: string, title: string, new_status = 'mastered') =>
  row(id, 'concept_status', {
    source_entity_id: '7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11',
    title,
    new_status,
    review_count: 12,
  })

// A body is one paragraph; its line breaks are part of the text.
const paragraph = (title: string, text: string) =>
  card(title).getByText((_, el) => el?.tagName === 'P' && el.textContent === text)

// [F1224-698] Status suggestions are a group of their own.
describe('PendingProposalsSection concept status', () => {
  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  // [F1224-698]
  it('a status suggestion has its own group', async () => {
    serve([
      row('n1', 'knowledge', { title: 'a note' }),
      suggestion('s1', 'forgetting curve'),
      row('c1', 'concept', { title: 'a concept' }),
    ])
    renderSection()
    await screen.findByRole('article', { name: 'forgetting curve' })

    // [F1224-751] The section's own title button is expanded too.
    const headings = screen
      .getAllByRole('button', { expanded: true })
      .filter((b) => !b.closest('h2'))
      .map((b) => b.textContent)
      .filter(Boolean)
    expect(headings).toEqual(['Concepts1', 'Concept status changes1', 'Knowledge1'])
    paragraph(
      'forgetting curve',
      'Suggests marking it "Mastered". Accept and it leaves your reviews.\n' +
        'The AI thinks you already know this concept.\n' +
        'Reviewed 12 times when this was suggested.',
    )

    await act(async () => {
      await i18next.changeLanguage('zh-TW')
    })
    paragraph(
      'forgetting curve',
      '建議改成「已熟練」，同意後不再排進複習。\nAI 認為你已經學會這個概念。\n提出建議時已複習 12 次。',
    )
  })
})

// Answers the list with `rows` and each single confirm with what `replies` holds for that id.
function serveConfirm(rows: unknown[], replies: Map<string, { status: number; error?: string }>) {
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init?: RequestInit) => {
      if (init?.method !== 'POST') return Promise.resolve(new Response(JSON.stringify(rows), { status: 200 }))
      const { status, error } = replies.get(url.split('/').slice(-2)[0]) ?? { status: 200 }
      return Promise.resolve(new Response(JSON.stringify(error ? { error } : {}), { status }))
    }),
  )
}

// [F1224-699] A refused accept or reject says why, in the interface language.
describe('PendingProposalsSection single failure reasons', () => {
  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  // [F1224-699]
  it.each([
    [
      'en',
      'Not processed: Its concept no longer exists.',
      'Not processed: Already handled or removed.',
      'Could not save. Try again.',
    ],
    ['zh-TW', '沒有處理：對應的概念已經不存在。', '沒有處理：已經處理過或不存在。', undefined],
  ])('says why a single accept was refused (%s)', async (lng, missing, handled, fallback) => {
    await i18next.changeLanguage(lng)
    const plain = fallback ?? i18next.t('common.errors.saveFailed')
    serveConfirm(
      [suggestion('s1', 'first'), suggestion('s2', 'second'), suggestion('s3', 'third')],
      new Map([
        ['s1', { status: 409, error: 'concept no longer exists' }],
        ['s2', { status: 500, error: 'internal error' }],
        ['s3', { status: 409, error: 'proposal not found or already resolved' }],
      ]),
    )
    renderSection()
    const user = userEvent.setup()
    await screen.findByRole('article', { name: 'first' })
    const accept = (title: string) =>
      user.click(card(title).getByRole('button', { name: i18next.t('knowledge.proposals.accept') }))
    const alertOf = async (title: string) => (await card(title).findByRole('alert')).textContent

    await accept('first')
    expect(await alertOf('first')).toBe(missing)
    expect(screen.getAllByRole('alert')).toHaveLength(1)
    expect(document.body.textContent).not.toMatch(/409|"error"/)

    await accept('second')
    expect(await alertOf('second')).toBe(plain)
    expect(card('first').queryByRole('alert')).toBeNull()
    expect(document.body.textContent).not.toContain('internal error')

    const reject = i18next.t('knowledge.proposals.reject')
    await user.click(card('third').getByRole('button', { name: reject }))
    await user.click(within(card('third').getByRole('dialog')).getByRole('button', { name: reject }))
    expect(await alertOf('third')).toBe(handled)
    expect(screen.getAllByRole('alert')).toHaveLength(1)
    expect(document.body.textContent).not.toContain('proposal not found')

    await accept('first')
    expect(await alertOf('first')).toBe(missing)
    expect(card('third').queryByRole('alert')).toBeNull()
  })

  // [F1224-709] Handled in another tab, or expired: say so and drop the card.
  it('drops a card that was handled elsewhere', async () => {
    const rows = [suggestion('s1', 'first'), suggestion('s2', 'second')]
    let left = rows
    vi.stubGlobal(
      'fetch',
      vi.fn((_url: string, init?: RequestInit) => {
        if (init?.method !== 'POST') return Promise.resolve(new Response(JSON.stringify(left), { status: 200 }))
        left = rows.slice(1)
        return Promise.resolve(new Response(JSON.stringify({ error: 'proposal already resolved' }), { status: 409 }))
      }),
    )
    renderSection()
    await screen.findByRole('article', { name: 'first' })
    await userEvent.setup().click(card('first').getByRole('button', { name: 'Accept' }))

    await waitFor(() => expect(screen.queryByRole('article', { name: 'first' })).toBeNull())
    expect(card('second').queryByRole('alert')).toBeNull()
    expect(toasts()).toEqual([{ type: 'info', message: 'Not processed: Already handled or removed.' }])
  })

  // [F1224-699]
  it('tells why status suggestions were not applied', async () => {
    serveBatch([suggestion('f1', 'task 1'), suggestion('f2', 'task 2')], {
      results: [
        { id: 'f1', ok: false, error: 'concept status already changed' },
        { id: 'f2', ok: false, error: 'concept no longer exists' },
      ],
    })
    await acceptAll(2)

    await waitFor(() =>
      expect(toasts()).toEqual([
        {
          type: 'error',
          message:
            "2 not processed and still selected. Its concept no longer exists: 1. The concept's status was already changed: 1.",
        },
      ]),
    )
    expect(checkbox('task 1')).toBeChecked()
    expect(checkbox('task 2')).toBeChecked()
  })
})

// [F1224-751] [F1224-756] A long queue no longer pushes the knowledge list away.
describe('PendingProposalsSection folding', () => {
  const titleButton = () => screen.getByRole('button', { name: /PENDING PROPOSALS/ })

  function renderAt(path: string) {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[path]}>
          <PendingProposalsSection />
        </MemoryRouter>
      </QueryClientProvider>,
    )
  }

  it('starts folded with the count, and unfolds', async () => {
    serve(five)
    renderAt('/knowledge')
    const user = userEvent.setup()
    await waitFor(() => expect(titleButton()).toHaveTextContent('5 awaiting review'))
    const none = () => {
      expect(titleButton()).toHaveAttribute('aria-expanded', 'false')
      expect(screen.queryAllByRole('article')).toHaveLength(0)
      expect(screen.queryAllByRole('tab')).toHaveLength(0)
      expect(screen.queryAllByRole('checkbox')).toHaveLength(0)
    }
    none()
    expect(titleButton()).toHaveClass('min-h-11')

    await user.click(titleButton())
    expect(titleButton()).toHaveAttribute('aria-expanded', 'true')
    expect(document.getElementById(titleButton().getAttribute('aria-controls') as string)).not.toBeNull()
    expect(screen.getAllByRole('article')).toHaveLength(5)
    expect(screen.getAllByRole('tab')).toHaveLength(4)

    await user.click(titleButton())
    none()
  })

  // Folded, a failed read is still visible.
  it('starts folded with the count, and unfolds: a failed read says so', async () => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('boom', { status: 500 }))))
    renderAt('/knowledge')
    await waitFor(() => expect(titleButton()).toHaveTextContent('Failed to load'))
    expect(titleButton()).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull()

    await userEvent.setup().click(titleButton())
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument()
  })

  // A link to one of the status tabs opens the section.
  it('starts unfolded when the address names a status', async () => {
    serve(five)
    renderAt('/knowledge?status=pending')
    await screen.findByRole('article', { name: 'task 1' })
    expect(titleButton()).toHaveAttribute('aria-expanded', 'true')
  })
})

// jsdom keeps the focus on a disabled control, so take it away and remove its holder
// (as in refocus.test.tsx).
function dropFocus() {
  const holder = document.body.appendChild(document.createElement('input'))
  holder.focus()
  holder.remove()
  expect(document.body).toHaveFocus()
}

/** Lets the frame in which the focus is moved go by. */
const settle = () => act(() => new Promise<void>((done) => setTimeout(done, 80)))

interface Answer {
  status?: number
  body?: unknown
  /** Rows the next read of the list no longer has. */
  drop?: string[]
}

/** A server that holds each write until it is answered. */
function liveServer(rows: { id: string }[]) {
  let list = rows
  let release: (answer: Answer) => void = () => {}
  vi.stubGlobal(
    'fetch',
    vi.fn((_url: string, init?: RequestInit) => {
      if (init?.method !== 'POST') return Promise.resolve(new Response(JSON.stringify(list)))
      return new Promise<Response>((resolve) => {
        release = ({ status = 200, body = {}, drop = [] }) => {
          list = list.filter((r) => !drop.includes(r.id))
          resolve(new Response(JSON.stringify(body), { status }))
        }
      })
    }),
  )
  return {
    async answer(answer: Answer) {
      await act(async () => release(answer))
    },
  }
}

// The page heading lives in KnowledgePage.
function renderWithHeading() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/knowledge?status=pending']}>
        <h1 id="knowledge-heading" tabIndex={-1}>Knowledge</h1>
        <input aria-label="elsewhere" />
        <PendingProposalsSection />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const three = five.slice(0, 3)
const taskCard = (n: number) => screen.getByRole('article', { name: `task ${n}` })
const queryTaskCard = (n: number) => screen.queryByRole('article', { name: `task ${n}` })
const heading = () => screen.getByRole('heading', { level: 1 })
const sectionButton = () => screen.getByRole('button', { name: /PENDING PROPOSALS/ })
const on = (n: number, name: string) => within(taskCard(n)).getByRole('button', { name })

async function pressAccept(n: number) {
  const button = on(n, 'Accept')
  await userEvent.setup().click(button)
  await waitFor(() => expect(button).toBeDisabled())
  dropFocus()
  return button
}

// [F1224-754] One card at a time.
describe('PendingProposalsSection single focus', () => {
  it.each([
    ['the next card', 1, 2],
    ['the previous card after the last one', 3, 2],
  ])('one card at a time keeps the focus: %s', async (_name, handled, expected) => {
    const server = liveServer(three)
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    await pressAccept(handled)
    await server.answer({ drop: [`f${handled}`] })

    await waitFor(() => expect(queryTaskCard(handled)).toBeNull())
    await waitFor(() => expect(taskCard(expected)).toHaveFocus())
  })

  it('one card at a time keeps the focus: the heading when nothing is pending', async () => {
    const server = liveServer([five[0]])
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    await pressAccept(1)
    await server.answer({ drop: ['f1'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await waitFor(() => expect(heading()).toHaveFocus())
  })

  it('one card at a time keeps the focus: a rejection goes to the next card', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    const user = userEvent.setup()
    await user.click(on(1, 'Reject'))
    await user.click(within(document.querySelector('dialog[open]') as HTMLElement).getByRole('button', { name: 'Reject' }))
    dropFocus()
    await server.answer({ drop: ['f1'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await waitFor(() => expect(taskCard(2)).toHaveFocus())
  })

  it('one card at a time keeps the focus: the button after a failure', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    const button = await pressAccept(2)
    await server.answer({ status: 500, body: { error: 'boom' } })

    await waitFor(() => expect(button).toHaveFocus())
  })

  it('one card at a time keeps the focus: the card reject button after a failed rejection', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    const user = userEvent.setup()
    const button = on(2, 'Reject')
    await user.click(button)
    await user.click(within(document.querySelector('dialog[open]') as HTMLElement).getByRole('button', { name: 'Reject' }))
    dropFocus()
    await server.answer({ status: 500, body: { error: 'boom' } })

    await waitFor(() => expect(button).toHaveFocus())
  })

  it('one card at a time keeps the focus: handled elsewhere goes to the next card', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    await pressAccept(1)
    await server.answer({ status: 409, body: { error: 'proposal not found or already resolved' }, drop: ['f1'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await waitFor(() => expect(taskCard(2)).toHaveFocus())
  })

  it('one card at a time keeps the focus: handled elsewhere with nothing left', async () => {
    const server = liveServer([five[0]])
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    await pressAccept(1)
    await server.answer({ status: 409, body: { error: 'proposal not found or already resolved' }, drop: ['f1'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await waitFor(() => expect(heading()).toHaveFocus())
  })

  // A card that is only waiting to be dropped from the list is not a place to land.
  it('one card at a time keeps the focus: skips a card that is about to leave', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    await pressAccept(2)
    await server.answer({}) // the read still has it
    await waitFor(() => expect(within(taskCard(2)).queryByRole('button', { name: 'Accept' })).toBeNull())
    await pressAccept(3)
    await server.answer({ drop: ['f2', 'f3'] })

    await waitFor(() => expect(queryTaskCard(3)).toBeNull())
    await waitFor(() => expect(taskCard(1)).toHaveFocus())
  })

  it('one card at a time keeps the focus: not when the reader has moved on', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await screen.findByRole('article', { name: 'task 1' })
    await pressAccept(1)
    const elsewhere = screen.getByLabelText('elsewhere')
    elsewhere.focus()
    await server.answer({ drop: ['f1'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await settle()
    expect(elsewhere).toHaveFocus()
  })
})

// [F1224-752] [F1224-754] A batch says what failed and leaves the focus somewhere useful.
describe('PendingProposalsSection batch focus', () => {
  const ok = (...ids: string[]) => ({ results: ids.map((id) => ({ id, ok: true })) })

  async function acceptSelected(numbers: number[]) {
    const user = userEvent.setup()
    await screen.findByRole('article', { name: 'task 1' })
    for (const n of numbers) await user.click(screen.getByRole('checkbox', { name: `Select proposal: task ${n}` }))
    const button = screen.getByRole('button', { name: `Accept ${numbers.length}` })
    await user.click(button)
    await waitFor(() => expect(button).toBeDisabled())
    dropFocus()
    return button
  }

  it('a batch keeps the focus', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await acceptSelected([1, 2])
    await server.answer({ body: ok('f1', 'f2'), drop: ['f1', 'f2'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await waitFor(() => expect(sectionButton()).toHaveFocus())
  })

  it('a batch keeps the focus: the heading when nothing is pending', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await acceptSelected([1, 2, 3])
    await server.answer({ body: ok('f1', 'f2', 'f3'), drop: ['f1', 'f2', 'f3'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await waitFor(() => expect(heading()).toHaveFocus())
  })

  it('a batch keeps the focus: the heading when the rest was handled elsewhere', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await acceptSelected([1, 2, 3])
    const gone = { id: 'f3', ok: false, error: 'proposal not found or already resolved' }
    await server.answer({ body: { results: [...ok('f1', 'f2').results, gone] }, drop: ['f1', 'f2', 'f3'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await waitFor(() => expect(heading()).toHaveFocus())
  })

  it('a batch keeps the focus: the same button when a row failed', async () => {
    const server = liveServer(three)
    renderWithHeading()
    await acceptSelected([1, 2])
    const results = [{ id: 'f1', ok: true }, { id: 'f2', ok: false, error: 'vague' }]
    await server.answer({ body: { results }, drop: ['f1'] })

    await waitFor(() => expect(queryTaskCard(1)).toBeNull())
    await waitFor(() => expect(screen.getByRole('button', { name: 'Accept 1' })).toHaveFocus())
  })

  it('a batch keeps the focus: the same button after a failed request', async () => {
    const server = liveServer(three)
    renderWithHeading()
    const button = await acceptSelected([1, 2])
    await server.answer({ status: 500, body: { error: 'boom' } })

    await waitFor(() => expect(button).toHaveFocus())
    expect(toasts()).toEqual([{ type: 'error', message: 'Could not save. Try again.' }])
  })

  it('a batch keeps the focus: the bar button after the confirm window', async () => {
    const server = liveServer(five)
    renderWithHeading()
    await acceptAll5()
    dropFocus()
    await server.answer({ status: 500, body: { error: 'boom' } })

    await waitFor(() => expect(screen.getByRole('button', { name: 'Accept 5' })).toHaveFocus())
  })

  async function acceptAll5() {
    const user = userEvent.setup()
    await screen.findByRole('article', { name: 'task 1' })
    await user.click(screen.getByRole('checkbox', { name: 'Select all proposals' }))
    await user.click(screen.getByRole('button', { name: 'Accept 5' }))
    const dialog = document.querySelector('dialog[open]') as HTMLElement
    await user.click(within(dialog).getByRole('button', { name: 'Accept all' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Accept 5' })).toBeDisabled())
  }
})

// [F1224-755] The server lists at most 200 of each type, except for what is pending.
describe('PendingProposalsSection long lists', () => {
  const many = (count: number) => Array.from({ length: count }, (_, i) => row(`m${i}`, 'task', { title: `many ${i}` }))
  const note = 'Only the newest 200 of each type are listed.'

  async function open(status: string, rows: unknown[]) {
    serve(rows)
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter initialEntries={[`/knowledge?status=${status}`]}>
          <PendingProposalsSection />
        </MemoryRouter>
      </QueryClientProvider>,
    )
    await screen.findByRole('article', { name: 'many 0' })
  }

  const selectedTab = () => screen.getByRole('tab', { selected: true }).textContent

  it.each([
    ['accepted', 200, true],
    ['all', 200, true],
    ['rejected', 199, false],
    ['pending', 1000, false],
  ])(
    'says when a list is cut short: %s with %i',
    async (status, count, cut) => {
      await open(status, many(count))
      expect(screen.queryByText(note) !== null).toBe(cut)
      expect(selectedTab()?.endsWith(`${count}${cut ? '+' : ''}`)).toBe(true)
    },
    60_000,
  )
})
