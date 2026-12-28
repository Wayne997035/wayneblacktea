// [F1224-331] The proposals page shows every type, including ones it does not know.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18next from 'i18next'
import { ProposalsPage } from './ProposalsPage'
import { useToastStore } from '../stores/toastStore'

const PAYLOADS: [string, Record<string, unknown>][] = [
  ['goal', { title: 'goal title', description: 'goal text' }],
  ['project', { name: 'p', title: 'project title', description: 'project text' }],
  ['task', { title: 'task title', description: 'task text' }],
  ['concept', { title: 'concept title', content: 'concept text' }],
  ['knowledge', { title: 'knowledge title', content: 'knowledge line one\nknowledge line two' }],
  ['decision', { title: 'decision title', decision: 'decision text', rationale: 'rationale text' }],
  // The shape internal/scheduler/playbook_promoter.go writes.
  [
    'playbook',
    { trigger_pattern: 'when the build breaks', action_template: 'read the log first', source_decision_ids: ['d1'] },
  ],
  ['brand_new', { title: 'new kind title', content: 'new kind text' }],
]

const proposals = PAYLOADS.map(([type, payload], i) => ({
  id: `p${i + 1}`,
  type,
  status: 'pending',
  payload,
  proposed_by: null,
  created_at: '2026-01-01T00:00:00Z',
  resolved_at: null,
}))

const posts: { url: string; body: unknown }[] = []

beforeEach(() => {
  posts.length = 0
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init?: RequestInit) => {
      if (init?.method === 'POST') {
        posts.push({ url, body: JSON.parse(String(init.body)) })
        return Promise.resolve(new Response(JSON.stringify({}), { status: 200 }))
      }
      return Promise.resolve(new Response(JSON.stringify(proposals), { status: 200 }))
    }),
  )
})

afterEach(async () => {
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

async function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <ProposalsPage />
    </QueryClientProvider>,
  )
  return screen.findAllByRole('article')
}

const cardWith = (text: string) => {
  const card = screen.getByText(text).closest('article')
  if (!card) throw new Error(`no card around ${text}`)
  return within(card)
}

describe('ProposalsPage proposal types', () => {
  // [F1224-331]
  it('lists all seven types and an unknown one with their names, titles and text', async () => {
    const cards = await renderPage()
    expect(cards).toHaveLength(8)

    const playbook = cardWith('when the build breaks')
    expect(playbook.getByText('read the log first')).toBeInTheDocument()
    expect(playbook.getByText('Playbook')).toBeInTheDocument()

    expect(cardWith('goal title').getByText('goal text')).toBeInTheDocument()
    expect(cardWith('project title').getByText('project text')).toBeInTheDocument()
    expect(cardWith('task title').getByText('task text')).toBeInTheDocument()
    expect(cardWith('task title').getByText('Task')).toBeInTheDocument()
    expect(cardWith('concept title').getByText('concept text')).toBeInTheDocument()
    expect(cardWith('knowledge title').getByText(/knowledge line one/)).toBeInTheDocument()
    expect(cardWith('decision title').getByText(/decision text\s+rationale text/)).toBeInTheDocument()
    expect(cardWith('new kind title').getByText('new kind text')).toBeInTheDocument()
    expect(cardWith('new kind title').getByText('Other')).toBeInTheDocument()
    expect(screen.queryByText('brand_new')).toBeNull()
  })

  // [F1224-331]
  it('an unknown type can still be rejected', async () => {
    const user = userEvent.setup()
    await renderPage()
    const card = cardWith('new kind title')

    await user.click(card.getByRole('button', { name: 'Reject' }))
    await user.click(card.getByRole('button', { name: 'Reject this proposal?' }))

    await waitFor(() => expect(posts).toHaveLength(1))
    expect(posts[0].url).toMatch(/\/api\/proposals\/p8\/confirm$/)
    expect(posts[0].body).toEqual({ action: 'reject' })
  })

  // [F1224-336] The page uses the expandable body, not its own clamped paragraph.
  it('long text on a card can be expanded', async () => {
    const user = userEvent.setup()
    await renderPage()
    const card = cardWith('knowledge title')

    await user.click(card.getByRole('button', { name: 'Show all' }))
    expect(card.getByRole('button', { name: 'Show less' })).toHaveAttribute('aria-expanded', 'true')
  })

  // [F1224-335]
  it.each([
    ['en', 'PENDING PROPOSALS'],
    ['zh-TW', '待審提案'],
  ])('heading in %s speaks of proposals', async (lng, heading) => {
    await i18next.changeLanguage(lng)
    await renderPage()
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent(heading)
    expect(screen.getByRole('tablist', { name: heading })).toBeInTheDocument()
  })
})

describe('ProposalsPage long title', () => {
  // [F1224-641]
  it('wraps a long unbroken title', async () => {
    const title = 'internal/'.padEnd(120, 'a')
    vi.stubGlobal(
      'fetch',
      vi.fn(() =>
        Promise.resolve(
          new Response(JSON.stringify([{ ...proposals[2], payload: { title } }]), { status: 200 }),
        ),
      ),
    )
    await renderPage()
    expect(screen.getByText(title)).toHaveClass('break-words')
  })
})

// [F1224-699] The page shows a status suggestion and the reason it could not be applied.
describe('ProposalsPage concept status', () => {
  // [F1224-698] [F1224-699]
  it('shows a status suggestion and why accepting it failed', async () => {
    const suggestion = {
      ...proposals[0],
      id: 's1',
      type: 'concept_status',
      payload: { source_entity_id: 'c1', title: 'forgetting curve', new_status: 'mastered', review_count: 12 },
    }
    let reply = { status: 409, error: 'concept status already changed' }
    vi.stubGlobal(
      'fetch',
      vi.fn((_url: string, init?: RequestInit) =>
        Promise.resolve(
          init?.method === 'POST'
            ? new Response(JSON.stringify({ error: reply.error }), { status: reply.status })
            : new Response(JSON.stringify([suggestion]), { status: 200 }),
        ),
      ),
    )
    const user = userEvent.setup()
    await renderPage()
    const card = cardWith('forgetting curve')
    expect(card.getByText('Concept status')).toBeInTheDocument()
    const body =
      'Suggests marking it "Mastered". Accept and it leaves your reviews.\n' +
      'The AI thinks you already know this concept.\n' +
      'Reviewed 12 times when this was suggested.'
    expect(card.getByText((_, el) => el?.tagName === 'P' && el.textContent === body)).toBeInTheDocument()

    await user.click(card.getByRole('button', { name: 'Accept' }))
    expect((await card.findByRole('alert')).textContent).toBe(
      "Not processed: The concept's status was already changed.",
    )

    reply = { status: 500, error: 'internal error' }
    await user.click(card.getByRole('button', { name: 'Accept' }))
    await waitFor(() => expect(card.getByRole('alert').textContent).toBe('Could not save. Try again.'))
    expect(screen.queryByText(/internal error/)).toBeNull()
  })
})

// [F1224-709] Handled in another tab, or expired: the card is out of date.
describe('ProposalsPage proposal handled elsewhere', () => {
  it('says so and drops the card; another refusal keeps it', async () => {
    useToastStore.setState({ toasts: [] })
    let error = 'goal not found'
    let handled = false
    vi.stubGlobal(
      'fetch',
      vi.fn((_url: string, init?: RequestInit) => {
        if (init?.method === 'POST') return Promise.resolve(new Response(JSON.stringify({ error }), { status: 409 }))
        return Promise.resolve(new Response(JSON.stringify(handled ? proposals.slice(1) : proposals), { status: 200 }))
      }),
    )
    const user = userEvent.setup()
    await renderPage()

    await user.click(cardWith('goal title').getByRole('button', { name: 'Accept' }))
    await cardWith('goal title').findByRole('alert')
    expect(useToastStore.getState().toasts).toEqual([])

    error = 'proposal already resolved'
    handled = true
    await user.click(cardWith('goal title').getByRole('button', { name: 'Accept' }))
    await waitFor(() => expect(screen.queryByText('goal title')).toBeNull())
    expect(screen.getByText('project title')).toBeInTheDocument()
    expect(useToastStore.getState().toasts.map(({ type, message }) => ({ type, message }))).toEqual([
      { type: 'info', message: 'Not processed: Already handled or removed.' },
    ])
  })
})

// [F1224-753]
describe('ProposalsPage failed read', () => {
  it('a failed read is not an empty list', async () => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('boom', { status: 500 }))))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(
      <QueryClientProvider client={client}>
        <ProposalsPage />
      </QueryClientProvider>,
    )

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load')
    expect(screen.queryByText(i18next.t('proposals.allCaughtUp'))).toBeNull()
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

// [F1224-754]
describe('ProposalsPage focus', () => {
  let answer: (status: number, error?: string, drop?: string) => Promise<void>

  beforeEach(() => {
    let list = proposals.slice(0, 3)
    vi.stubGlobal(
      'fetch',
      vi.fn((_url: string, init?: RequestInit) => {
        if (init?.method !== 'POST') return Promise.resolve(new Response(JSON.stringify(list)))
        return new Promise<Response>((resolve) => {
          answer = async (status, error, drop) => {
            list = list.filter((p) => p.id !== drop)
            await act(async () => resolve(new Response(JSON.stringify({ error }), { status })))
          }
        })
      }),
    )
  })

  const cardOf = (title: string) => screen.getByText(title).closest('article') as HTMLElement

  async function accept(title: string) {
    const button = within(cardOf(title)).getByRole('button', { name: 'Accept' })
    await userEvent.setup().click(button)
    await waitFor(() => expect(button).toBeDisabled())
    dropFocus()
    return button
  }

  it.each([
    ['the next card', 'goal title', 'p1', 'project title'],
    ['the previous card after the last one', 'task title', 'p3', 'project title'],
  ])('handling a proposal moves the focus to the next one: %s', async (_name, title, id, expected) => {
    await renderPage()
    await accept(title)
    await answer(200, undefined, id)

    await waitFor(() => expect(screen.queryByText(title)).toBeNull())
    await waitFor(() => expect(cardOf(expected)).toHaveFocus())
  })

  it('handling a proposal moves the focus to the next one: a rejection too', async () => {
    await renderPage()
    const user = userEvent.setup()
    const reject = within(cardOf('goal title')).getByRole('button', { name: 'Reject' })
    await user.click(reject)
    await user.click(within(cardOf('goal title')).getByRole('button', { name: 'Reject this proposal?' }))
    dropFocus()
    await answer(200, undefined, 'p1')

    await waitFor(() => expect(cardOf('project title')).toHaveFocus())
  })

  it('handling a proposal moves the focus to the next one: the heading when none is left', async () => {
    await renderPage()
    await accept('goal title')
    await answer(200, undefined, 'p1')
    await waitFor(() => expect(screen.queryByText('goal title')).toBeNull())
    await accept('project title')
    await answer(200, undefined, 'p2')
    await waitFor(() => expect(screen.queryByText('project title')).toBeNull())
    await accept('task title')
    await answer(200, undefined, 'p3')

    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveFocus())
  })

  it('handling a proposal moves the focus to the next one: back to the button on failure', async () => {
    await renderPage()
    const button = await accept('project title')
    await answer(500, 'boom')

    await waitFor(() => expect(button).toHaveFocus())
  })

  it('handling a proposal moves the focus to the next one: handled elsewhere', async () => {
    await renderPage()
    await accept('goal title')
    await answer(409, 'proposal already resolved', 'p1')

    await waitFor(() => expect(screen.queryByText('goal title')).toBeNull())
    await waitFor(() => expect(cardOf('project title')).toHaveFocus())
  })

  it('handling a proposal moves the focus to the next one: not when the reader has moved on', async () => {
    await renderPage()
    await accept('goal title')
    const elsewhere = document.body.appendChild(document.createElement('input'))
    elsewhere.focus()
    await answer(200, undefined, 'p1')

    await waitFor(() => expect(screen.queryByText('goal title')).toBeNull())
    await settle()
    expect(elsewhere).toHaveFocus()
    elsewhere.remove()
  })
})

// [F1224-755]
describe('ProposalsPage long lists', () => {
  const note = 'Only the newest 200 of each type are listed.'
  const many = (count: number, type: string) =>
    Array.from({ length: count }, (_, i) => ({ ...proposals[2], id: `${type}${i}`, type, payload: { title: `${type} ${i}` } }))

  it.each([
    ['accepted', 'one type at the limit', many(200, 'task'), true],
    ['accepted', 'two types below it', [...many(150, 'task'), ...many(150, 'goal')], false],
    ['pending', 'a long pending list', many(1000, 'task'), false],
  ])(
    'says when a list is cut short: %s, %s',
    async (tab, _name, rows, cut) => {
      vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response(JSON.stringify(rows)))))
      await renderPage()
      if (tab !== 'pending') await userEvent.setup().click(screen.getByRole('tab', { name: 'Accepted' }))
      await screen.findAllByRole('article')
      expect(screen.queryByText(note) !== null).toBe(cut)
    },
    60_000,
  )
})
