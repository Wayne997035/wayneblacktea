// [F1224-163] The streak unit follows the interface language.
import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, act } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { LearningHistoryPage } from './LearningHistoryPage'

const history = vi.hoisted(() => ({ items: [] as unknown[] }))
vi.mock('../hooks/useLearningHistory', () => ({
  useLearningHistory: () => ({ data: history.items, isLoading: false, isError: false }),
}))

vi.mock('../hooks/useLearningStats', () => ({
  useLearningStats: () => ({
    data: { total_reviews: 9, reviews_7d: 2, mastered: 1, total_concepts: 4, streak_days: 7 },
    isLoading: false,
  }),
}))

afterEach(async () => {
  await i18next.changeLanguage('en')
})

describe('LearningHistoryPage', () => {
  // [F1224-163]
  it('streak unit is translated', async () => {
    await i18next.changeLanguage('zh-TW')
    render(
      <MemoryRouter>
        <LearningHistoryPage />
      </MemoryRouter>,
    )
    expect(screen.getByText('7 天')).toBeInTheDocument()
    expect(screen.queryByText('7d')).toBeNull()

    await act(async () => {
      await i18next.changeLanguage('en')
    })
    expect(screen.getByText('7d')).toBeInTheDocument()
  })

  // [F1224-341] The status badge and the heatmap cells follow the language.
  it.each([
    ['en', 'Reviewing', ['1 review', '2 reviews']],
    ['zh-TW', '複習中', ['1 次複習', '2 次複習']],
  ])('status label and heatmap cells in %s', async (lng, status, cells) => {
    await i18next.changeLanguage(lng)
    // A few days back: the grid's newest cell depends on the machine's timezone.
    const today = new Date(Date.now() - 3 * 86_400_000).toISOString()
    const yesterday = new Date(Date.now() - 4 * 86_400_000).toISOString()
    const item = (id: string, last: string) => ({
      id, title: id, status: 'reviewing', tags: [], review_count: 1,
      last_reviewed_at: last, first_reviewed_at: null, next_review_at: null,
    })
    history.items = [item('a', today), item('b', yesterday), item('c', yesterday)]
    render(
      <MemoryRouter>
        <LearningHistoryPage />
      </MemoryRouter>,
    )
    // One badge per card; the filter tab of the same name is the fourth match.
    expect(screen.getAllByText(status)).toHaveLength(4)
    const titles = screen.getAllByRole('gridcell').map((c) => c.getAttribute('title') ?? '')
    const separator = lng === 'en' ? ': ' : '：'
    expect(titles).toContain(`${today.slice(0, 10)}${separator}${cells[0]}`)
    expect(titles).toContain(`${yesterday.slice(0, 10)}${separator}${cells[1]}`)
    history.items = []
  })
})
