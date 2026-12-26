// [F1224-163] The streak unit follows the interface language.
import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, act } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { LearningHistoryPage } from './LearningHistoryPage'

vi.mock('../hooks/useLearningHistory', () => ({
  useLearningHistory: () => ({ data: [], isLoading: false, isError: false }),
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
})
