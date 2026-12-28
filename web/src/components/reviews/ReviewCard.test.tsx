// [F0925-20] ReviewCard must only show "已記錄" after the backend confirms
// the write; a failed submit must show a visible, retryable error and keep
// the rating buttons available.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { ReviewCard } from './ReviewCard'
import type { DueReview } from '../../types/api'

const submitReviewMock = vi.fn()
const useSubmitReviewMock = vi.fn()

vi.mock('../../hooks/useReviews', () => ({
  useSubmitReview: () => useSubmitReviewMock(),
}))

function makeMutation(impl: typeof submitReviewMock, overrides: Record<string, unknown> = {}) {
  return { mutate: impl, isPending: false, variables: undefined, ...overrides }
}

const review: DueReview = {
  concept_id: 'c1',
  schedule_id: 's1',
  title: 'Test concept',
  content: 'Some content to review',
  stability: 2,
  difficulty: 3,
  due_date: '2026-09-20T00:00:00Z',
  review_count: 1,
}

beforeEach(() => {
  submitReviewMock.mockReset()
  useSubmitReviewMock.mockReturnValue(makeMutation(submitReviewMock))
})

afterEach(() => {
  vi.restoreAllMocks()
})

describe('ReviewCard', () => {
  it('shows "已記錄" only after the API confirms success', async () => {
    submitReviewMock.mockImplementation((_vars, { onSuccess }: { onSuccess: () => void }) => {
      onSuccess()
    })
    const user = userEvent.setup()
    render(<ReviewCard review={review} />)

    await user.click(screen.getByRole('button', { name: 'Good' }))

    // [F0925-24] Chinese literal replaced by i18n; en.json's translated value asserted here.
    await waitFor(() => expect(screen.getByText(/Recorded/)).toBeInTheDocument())
  })

  it('does NOT show "已記錄" and shows a retryable error when the API fails', async () => {
    submitReviewMock.mockImplementation((_vars, { onError }: { onError: () => void }) => {
      onError()
    })
    const user = userEvent.setup()
    render(<ReviewCard review={review} />)

    await user.click(screen.getByRole('button', { name: 'Good' }))

    await waitFor(() => expect(screen.getByText('Failed to save your rating. Try again.')).toBeInTheDocument())
    // [F0925-24] Chinese literal replaced by i18n; en.json's translated value asserted here.
    expect(screen.queryByText(/Recorded/)).not.toBeInTheDocument()
    // Rating buttons remain so the user can retry.
    expect(screen.getByRole('button', { name: 'Good' })).toBeInTheDocument()
  })

  // [F0925-20] Positive control: temporarily restoring the pre-fix
  // unconditional setRated() call must make this test fail, proving the
  // test actually exercises the guard. Run manually (not part of CI):
  //   1. In ReviewCard.tsx, move `setRated(...)` back out of onSuccess so it
  //      runs unconditionally after submitReview(), like onError test above.
  //   2. `npx vitest run src/components/reviews/ReviewCard.test.tsx` → this
  //      test goes red (finds "已記錄" after a failed submit).
  //   3. Revert — this test goes green again.
  it('positive control: error path stays on the rating buttons (no false success)', async () => {
    submitReviewMock.mockImplementation((_vars, { onError }: { onError: () => void }) => {
      onError()
    })
    const user = userEvent.setup()
    render(<ReviewCard review={review} />)

    await user.click(screen.getByRole('button', { name: 'Easy' }))

    await waitFor(() => expect(screen.getByRole('alert')).toBeInTheDocument())
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })
})

// [F1224-163] The due label follows the interface language.
describe('ReviewCard due label in zh-TW', () => {
  const DAY = 86_400_000

  beforeEach(async () => {
    await i18next.changeLanguage('zh-TW')
  })

  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  function cardText(due: Date): string {
    const { container } = render(<ReviewCard review={{ ...review, title: '概念', content: '內容', due_date: due.toISOString() }} />)
    return container.textContent ?? ''
  }

  // [F1224-163]
  it('localises today', () => {
    const text = cardText(new Date(Date.now() - 60_000))
    expect(text).toContain('今天')
    expect(text).not.toContain('Today')
  })

  // [F1224-163]
  it('localises yesterday', () => {
    const text = cardText(new Date(Date.now() - DAY - 60_000))
    expect(text).toContain('昨天')
    expect(text).not.toContain('Yesterday')
  })

  // [F1224-163]
  it('localises days ago', () => {
    const text = cardText(new Date(Date.now() - 4 * DAY - 60_000))
    expect(text).toContain('4 天前')
    expect(text).not.toContain('ago')
  })

  // [F1224-163] Both languages are checked: a formatter that ignored the
  // interface language would still match whichever one the machine uses.
  it.each(['zh-TW', 'en'])('localises a future date in %s', async (lang) => {
    await i18next.changeLanguage(lang)
    const future = new Date(Date.now() + 10 * DAY)
    expect(cardText(future)).toContain(future.toLocaleDateString(lang))
  })
})

// [F1224-750] White text needs fills made for it, not the accent text colours.
describe('ReviewCard rating colours', () => {
  it('the rating buttons use the rating colours', () => {
    render(<ReviewCard review={review} />)
    const fill = (name: string) => screen.getByRole('button', { name }).style.background
    expect(['Again', 'Hard', 'Good', 'Easy'].map(fill)).toEqual([
      'var(--color-rating-again)',
      'var(--color-rating-hard)',
      'var(--color-rating-good)',
      'var(--color-rating-easy)',
    ])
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
describe('ReviewCard focus', () => {
  type Callbacks = { onSuccess: () => void; onError: () => void }
  let answer: Callbacks

  beforeEach(() => {
    submitReviewMock.mockImplementation((_vars, callbacks: Callbacks) => {
      answer = callbacks
    })
  })

  // The heading lives in ReviewsPage; the list is the cards' parent.
  function renderList(count: number) {
    render(
      <>
        <h1 id="reviews-heading" tabIndex={-1}>Reviews</h1>
        <input aria-label="elsewhere" />
        <div>
          {Array.from({ length: count }, (_, i) => (
            <ReviewCard key={i} review={{ ...review, schedule_id: `s${i}`, title: `concept ${i + 1}` }} />
          ))}
        </div>
      </>,
    )
  }

  const cardAt = (n: number) => screen.getByText(`concept ${n}`).closest('article') as HTMLElement

  /** Rates the n-th card "Good" and lets the answer arrive with the focus already lost. */
  async function rate(n: number, outcome: keyof Callbacks) {
    const button = within(cardAt(n)).getByRole('button', { name: 'Good' })
    await userEvent.setup().click(button)
    dropFocus()
    act(() => answer[outcome]())
    return button
  }

  it.each([
    ['the next card', 3, 2, 3],
    ['the previous card after the last one', 3, 3, 2],
  ])('rating moves the focus to the next card: %s', async (_name, count, rated, expected) => {
    renderList(count)
    await rate(rated, 'onSuccess')
    await waitFor(() => expect(cardAt(expected)).toHaveFocus())
  })

  it('rating moves the focus to the next card: the heading when none is left', async () => {
    renderList(1)
    await rate(1, 'onSuccess')
    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveFocus())
  })

  it('rating moves the focus to the next card: not when the reader has moved on', async () => {
    renderList(3)
    await userEvent.setup().click(within(cardAt(2)).getByRole('button', { name: 'Good' }))
    const elsewhere = screen.getByLabelText('elsewhere')
    elsewhere.focus()
    act(() => answer.onSuccess())
    await settle()
    expect(elsewhere).toHaveFocus()
  })

  it('a failed rating gives the focus back', async () => {
    renderList(3)
    const button = await rate(2, 'onError')
    await waitFor(() => expect(button).toHaveFocus())
  })
})
