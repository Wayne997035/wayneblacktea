// [F1224-163] The "updated" line is fully in the interface language.
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { render } from '@testing-library/react'
import i18next from 'i18next'
import { ProjectCard } from './ProjectCard'
import type { Project } from '../../types/api'

const DAY = 86_400_000

beforeEach(async () => {
  await i18next.changeLanguage('zh-TW')
})

afterEach(async () => {
  await i18next.changeLanguage('en')
})

function cardText(updatedAt: Date): string {
  const project: Project = {
    id: 'p1',
    name: 'demo',
    title: '示範專案',
    status: 'active',
    area: '工程',
    priority: 3,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: updatedAt.toISOString(),
  }
  const { container } = render(<ProjectCard project={project} variant="expanded" />)
  return container.textContent ?? ''
}

describe('ProjectCard updated line in zh-TW', () => {
  // [F1224-163]
  it('localises today', () => {
    const text = cardText(new Date(Date.now() - 60_000))
    expect(text).toContain('更新於 今天')
    expect(text).not.toMatch(/Updated|today/)
  })

  // [F1224-163]
  it('localises yesterday', () => {
    const text = cardText(new Date(Date.now() - DAY - 60_000))
    expect(text).toContain('更新於 昨天')
    expect(text).not.toMatch(/Updated|yesterday/)
  })

  // [F1224-163]
  it('localises days ago', () => {
    const text = cardText(new Date(Date.now() - 5 * DAY - 60_000))
    expect(text).toContain('更新於 5 天前')
    expect(text).not.toMatch(/Updated|ago/)
  })

  // [F1224-163] Both languages are checked: a formatter that ignored the
  // interface language would still match whichever one the machine uses.
  it.each([
    ['zh-TW', '更新於'],
    ['en', 'Updated'],
  ])('localises the date of an old project in %s', async (lang, prefix) => {
    await i18next.changeLanguage(lang)
    const old = new Date(Date.now() - 90 * DAY)
    expect(cardText(old)).toContain(`${prefix} ${old.toLocaleDateString(lang)}`)
  })
})
