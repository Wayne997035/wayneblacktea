// [F1224-163] Days left / overdue follow the interface language.
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { render } from '@testing-library/react'
import i18next from 'i18next'
import { GoalCard } from './GoalCard'
import type { Goal } from '../../types/api'

const DAY = 86_400_000

beforeEach(async () => {
  await i18next.changeLanguage('zh-TW')
})

afterEach(async () => {
  await i18next.changeLanguage('en')
})

function cardText(due: Date): string {
  const goal: Goal = {
    id: 'g1',
    title: '跑完馬拉松',
    status: 'active',
    due_date: due.toISOString(),
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
  }
  const { container } = render(<GoalCard goal={goal} completedTasks={0} totalTasks={0} />)
  return container.textContent ?? ''
}

describe('GoalCard due label in zh-TW', () => {
  // [F1224-163]
  it('localises days left within a week', () => {
    const text = cardText(new Date(Date.now() + 3 * DAY - 60_000))
    expect(text).toContain('剩 3 天')
    expect(text).not.toContain('left')
  })

  // [F1224-163]
  it('localises days left beyond a week', () => {
    const text = cardText(new Date(Date.now() + 30 * DAY - 60_000))
    expect(text).toContain('剩 30 天')
    expect(text).not.toContain('left')
  })

  // [F1224-163]
  it('localises overdue', () => {
    const text = cardText(new Date(Date.now() - 2 * DAY - 60_000))
    expect(text).toContain('逾期 2 天')
    expect(text).not.toContain('overdue')
  })
})
