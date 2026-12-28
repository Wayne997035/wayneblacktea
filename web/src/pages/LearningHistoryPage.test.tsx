// [F1224-163] The streak unit follows the interface language.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, act } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { LearningHistoryPage } from './LearningHistoryPage'
import { taipeiDay } from '../utils/dueDate'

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
    expect(titles).toContain(`${taipeiDay(new Date(today))}${separator}${cells[0]}`)
    expect(titles).toContain(`${taipeiDay(new Date(yesterday))}${separator}${cells[1]}`)
    history.items = []
  })

  // [F1224-400] A day is a Taipei day, wherever the browser is.
  describe.each(['Asia/Taipei', 'America/Los_Angeles', 'UTC'])('heatmap days in %s', (zone) => {
    beforeEach(() => {
      vi.stubEnv('TZ', zone)
      vi.useFakeTimers({ toFake: ['Date'] })
    })
    afterEach(() => {
      vi.useRealTimers()
      vi.unstubAllEnvs()
      history.items = []
    })

    it.each([
      // now, a review just before it, the Taipei day of both
      ['2026-12-23T23:30:00Z', '2026-12-23T23:10:00Z', '2026-12-24'],
      ['2026-12-24T15:59:00Z', '2026-12-23T16:00:00Z', '2026-12-24'],
      ['2026-12-24T16:00:00Z', '2026-12-24T16:00:00Z', '2026-12-25'],
    ])('at %s a review from %s is on the last cell, %s', (now, reviewed, day) => {
      vi.setSystemTime(new Date(now))
      history.items = [{
        id: 'a', title: 'a', status: 'reviewing', tags: [], review_count: 1,
        last_reviewed_at: reviewed, first_reviewed_at: null, next_review_at: null,
      }]
      render(
        <MemoryRouter>
          <LearningHistoryPage />
        </MemoryRouter>,
      )
      const cells = screen.getAllByRole('gridcell')
      expect(cells).toHaveLength(90)
      expect(cells[89]).toHaveAttribute('title', `${day}: 1 review`)
    })

    it('puts the first day under its own weekday', () => {
      // 90 days ending on Thursday 2026-12-24 start on Saturday 2026-09-26.
      vi.setSystemTime(new Date('2026-12-23T23:30:00Z'))
      render(
        <MemoryRouter>
          <LearningHistoryPage />
        </MemoryRouter>,
      )
      const grid = screen.getByRole('grid')
      expect(grid.children[5]).toHaveAttribute('title', '2026-09-26')
      expect(grid.children[4]).not.toHaveAttribute('title')
    })
  })

  // [F1224-401] The weekday row follows the interface language, Monday first.
  it.each([
    ['en', ['M', 'T', 'W', 'T', 'F', 'S', 'S']],
    ['zh-TW', ['一', '二', '三', '四', '五', '六', '日']],
  ])('weekday initials in %s', async (lng, initials) => {
    await i18next.changeLanguage(lng)
    render(
      <MemoryRouter>
        <LearningHistoryPage />
      </MemoryRouter>,
    )
    const header = screen.getByRole('grid').previousElementSibling
    expect(Array.from(header?.children ?? [], (c) => c.textContent)).toEqual(initials)
  })
})
