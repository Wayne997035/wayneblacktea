import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { KnowledgePage } from './KnowledgePage'

// The tests below `describe('KnowledgePage')` talk to a stubbed server through the real hooks.
const hooks = vi.hoisted(() => ({ real: false }))

vi.mock('../hooks/useKnowledge', async (importOriginal) => {
  const real = await importOriginal<typeof import('../hooks/useKnowledge')>()
  const idle = { data: [], isLoading: false, isError: false }
  return {
    useKnowledge: () => (hooks.real ? real.useKnowledge() : idle),
    useKnowledgeSearch: (q: string) => (hooks.real ? real.useKnowledgeSearch(q) : idle),
    useCreateKnowledge: () =>
      hooks.real ? real.useCreateKnowledge() : { mutate: vi.fn(), isPending: false, isError: false },
  }
})
vi.mock('../components/knowledge/PendingProposalsSection', () => ({
  PendingProposalsSection: () => null,
}))

afterEach(async () => {
  await i18next.changeLanguage('en')
})

describe('KnowledgePage', () => {
  // [F1224-341]
  it.each([
    ['en', ['Article', 'TIL', 'Bookmark', 'Note']],
    ['zh-TW', ['文章', '今日所學', '書籤', '筆記']],
  ])('type options in %s', async (lng, names) => {
    await i18next.changeLanguage(lng)
    render(<KnowledgePage />)
    // The header button comes first; the empty state offers the same action.
    await userEvent.setup().click(screen.getAllByRole('button', { name: i18next.t('knowledge.addEntry') })[0])

    expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual(names)
  })
})

/** The server: the list, and what the next write answers. */
let listStatus = 200
let writeStatus = 201

function serveKnowledge() {
  hooks.real = true
  listStatus = 200
  writeStatus = 201
  vi.stubGlobal(
    'fetch',
    vi.fn((_url: string, init?: RequestInit) => {
      const status = init?.method === 'POST' ? writeStatus : listStatus
      const body = init?.method === 'POST' ? {} : []
      return Promise.resolve(new Response(JSON.stringify(status < 400 ? body : { error: 'zz' }), { status }))
    }),
  )
}

function renderWithServer() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <KnowledgePage />
    </QueryClientProvider>,
  )
}

async function fillForm(user: ReturnType<typeof userEvent.setup>) {
  // The form takes the focus shortly after it opens; type once it has.
  await waitFor(() => expect(screen.getByLabelText('Type')).toHaveFocus())
  await user.type(screen.getByLabelText(/^Title/), 'x')
  await user.type(screen.getByLabelText(/^Content/), 'y')
}

describe('KnowledgePage against a server', () => {
  beforeEach(serveKnowledge)

  afterEach(() => {
    // Unmount first: switching the hooks under a mounted page breaks React's hook order.
    cleanup()
    hooks.real = false
    vi.unstubAllGlobals()
  })

  // [F1224-753]
  it('a failed read is not an empty list', async () => {
    listStatus = 500
    renderWithServer()

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load')
    expect(screen.queryByText(i18next.t('knowledge.noItems'))).toBeNull()
  })

  // [F1224-752]
  it('a failed save says so', async () => {
    writeStatus = 500
    renderWithServer()
    const user = userEvent.setup()
    await user.click((await screen.findAllByRole('button', { name: 'Add Entry' }))[0])
    await fillForm(user)
    await user.click(screen.getByRole('button', { name: 'Add' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Could not save. Try again.')
    expect(screen.queryByText('Failed to load')).toBeNull()
  })
})
