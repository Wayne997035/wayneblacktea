import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { KnowledgePage } from './KnowledgePage'

vi.mock('../hooks/useKnowledge', () => ({
  useKnowledge: () => ({ data: [], isLoading: false, isError: false }),
  useKnowledgeSearch: () => ({ data: [], isLoading: false, isError: false }),
  useCreateKnowledge: () => ({ mutate: vi.fn(), isPending: false, isError: false }),
}))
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
