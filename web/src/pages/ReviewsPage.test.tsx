// [F0925-21] SuggestionItem's "已加入" must only render after onAdd's
// promise resolves; a rejection must surface a visible, retryable error
// and leave the "加入學習" button enabled.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18next from 'i18next'
import { ReviewsPage } from './ReviewsPage'
import type { LearningSuggestion } from '../types/api'

const addFromKnowledgeMutateAsync = vi.fn()
const createConceptMutateAsync = vi.fn()
const useReviewsMock = vi.fn()
const useCreateConceptMock = vi.fn()
const useLearningSuggestionsMock = vi.fn()
const useCreateConceptFromKnowledgeMock = vi.fn()

vi.mock('../hooks/useReviews', () => ({
  useReviews: () => useReviewsMock(),
  useCreateConcept: () => useCreateConceptMock(),
  useLearningSuggestions: () => useLearningSuggestionsMock(),
  useCreateConceptFromKnowledge: () => useCreateConceptFromKnowledgeMock(),
}))

const suggestion: LearningSuggestion = {
  id: 'k1',
  title: 'Some knowledge item',
  content: 'content body',
  tags: [],
}

beforeEach(() => {
  addFromKnowledgeMutateAsync.mockReset()
  createConceptMutateAsync.mockReset()
  useReviewsMock.mockReturnValue({ data: [], isLoading: false, isError: false })
  useCreateConceptMock.mockReturnValue({
    mutate: vi.fn(),
    mutateAsync: createConceptMutateAsync,
    isPending: false,
    isError: false,
  })
  useLearningSuggestionsMock.mockReturnValue({
    data: { knowledge_items: [suggestion], decisions: [] },
    isLoading: false,
    isError: false,
  })
  useCreateConceptFromKnowledgeMock.mockReturnValue({
    mutateAsync: addFromKnowledgeMutateAsync,
    isPending: false,
  })
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('ReviewsPage — AI suggestions add flow', () => {
  it('shows "已加入" only after the add mutation resolves', async () => {
    addFromKnowledgeMutateAsync.mockResolvedValue({})
    const user = userEvent.setup()
    render(<ReviewsPage />)

    const button = await screen.findByRole('button', { name: `Add to learning: ${suggestion.title}` })
    await user.click(button)

    // [F0925-24] Chinese literal replaced by i18n; en.json's translated value asserted here.
    await waitFor(() => expect(screen.getByText('Added')).toBeInTheDocument())
  })

  it('does NOT show "已加入" and shows a retryable error when the add mutation rejects', async () => {
    addFromKnowledgeMutateAsync.mockRejectedValue(new Error('500'))
    const user = userEvent.setup()
    render(<ReviewsPage />)

    const button = await screen.findByRole('button', { name: `Add to learning: ${suggestion.title}` })
    await user.click(button)

    await waitFor(() => expect(screen.getByText('Failed to add. Try again.')).toBeInTheDocument())
    // [F0925-24] Chinese literal replaced by i18n; en.json's translated value asserted here.
    expect(screen.queryByText('Added')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: `Add to learning: ${suggestion.title}` })).not.toBeDisabled()
  })

  // [F1224-341]
  it('labels the suggestion kinds in Chinese in zh-TW', async () => {
    await i18next.changeLanguage('zh-TW')
    useLearningSuggestionsMock.mockReturnValue({
      data: { knowledge_items: [suggestion], decisions: [{ ...suggestion, id: 'd1' }] },
      isLoading: false,
      isError: false,
    })
    render(<ReviewsPage />)

    expect(await screen.findByText(i18next.t('search.type.knowledge'))).toBeInTheDocument()
    expect(screen.getByText(i18next.t('search.type.decision'))).toBeInTheDocument()
    expect(screen.queryByText('Knowledge')).toBeNull()
    expect(screen.queryByText('Decision')).toBeNull()
    await i18next.changeLanguage('en')
  })
})

const real = await vi.importActual<typeof import('../hooks/useReviews')>('../hooks/useReviews')

/** The server: the due list, and what the next write answers. */
let listStatus = 200
let writeStatus = 201

function serveReviews() {
  listStatus = 200
  writeStatus = 201
  useReviewsMock.mockImplementation(real.useReviews)
  useCreateConceptMock.mockImplementation(real.useCreateConcept)
  useLearningSuggestionsMock.mockReturnValue({ data: undefined, isLoading: false, isError: true })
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
      <ReviewsPage />
    </QueryClientProvider>,
  )
}

const headerButton = () => screen.getByRole('button', { name: 'Add Concept', expanded: false })

async function fillForm(user: ReturnType<typeof userEvent.setup>) {
  // The form takes the focus shortly after it opens; type once it has.
  await waitFor(() => expect(screen.getByLabelText(/^Title/)).toHaveFocus())
  await user.type(screen.getByLabelText(/^Title/), 'x')
  await user.type(screen.getByLabelText(/^Content/), 'y')
}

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

describe('ReviewsPage against a server', () => {
  beforeEach(serveReviews)

  afterEach(() => {
    cleanup() // unmount before the hooks are switched back
    useReviewsMock.mockReset()
    useCreateConceptMock.mockReset()
    vi.unstubAllGlobals()
  })

  // [F1224-753]
  it('a failed read is not an empty list', async () => {
    listStatus = 500
    renderWithServer()

    expect(await screen.findByRole('alert')).toHaveTextContent('Failed to load')
    expect(screen.queryByText(i18next.t('reviews.noDue'))).toBeNull()
    expect(screen.queryByText(i18next.t('reviews.dueCount', { count: 0 }))).toBeNull()
  })

  // [F1224-754]
  it('the form hands the focus back', async () => {
    renderWithServer()
    const user = userEvent.setup()
    await user.click(headerButton())
    await fillForm(user)
    await user.click(screen.getByRole('button', { name: 'Add' }))
    dropFocus()

    await waitFor(() => expect(screen.queryByLabelText(/^Content/)).toBeNull())
    await waitFor(() => expect(headerButton()).toHaveFocus())
  })

  it('the form hands the focus back: cancelled from the empty state', async () => {
    renderWithServer()
    const user = userEvent.setup()
    await screen.findByText(i18next.t('reviews.noDue'))
    const opener = screen.getAllByRole('button', { name: 'Add Concept' })[1]
    await user.click(opener)
    // Two controls say Cancel: the close icon and the button.
    await user.click(screen.getAllByRole('button', { name: 'Cancel' })[1])

    await waitFor(() => expect(opener).toHaveFocus())
  })

  it('the form hands the focus back: not when the reader has moved on', async () => {
    renderWithServer()
    const user = userEvent.setup()
    await user.click(headerButton())
    await fillForm(user)
    await user.click(screen.getByRole('button', { name: 'Add' }))
    const elsewhere = document.body.appendChild(document.createElement('input'))
    elsewhere.focus()

    await waitFor(() => expect(screen.queryByLabelText(/^Content/)).toBeNull())
    await settle()
    expect(elsewhere).toHaveFocus()
    elsewhere.remove()
  })

  // [F1224-752]
  it('a failed save says so', async () => {
    writeStatus = 500
    renderWithServer()
    const user = userEvent.setup()
    await user.click(headerButton())
    await fillForm(user)
    await user.click(screen.getByRole('button', { name: 'Add' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Could not save. Try again.')
    expect(screen.queryByText('Failed to load')).toBeNull()
  })
})
