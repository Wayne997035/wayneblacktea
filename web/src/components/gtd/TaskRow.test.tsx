// [F0929-53] TaskRow's PR link href must go through the shared safeHref()
// scheme allowlist (http/https/wbt, control-char/leading-whitespace
// rejection) instead of a hand-rolled `startsWith('https://')` guard, so it
// gets the same XSS hardening as KnowledgeCard.tsx's link.
import { describe, it, expect, afterEach } from 'vitest'
import { render, screen, act } from '@testing-library/react'
import i18next from 'i18next'
import { TaskRow } from './TaskRow'
import type { Task } from '../../types/api'

function makeTask(overrides: Partial<Task>): Task {
  return {
    id: 't1',
    project_id: null,
    title: 'Ship the thing',
    status: 'in_progress',
    area: 'Engineering',
    priority: 3,
    created_at: '2026-05-01T00:00:00Z',
    updated_at: '2026-05-01T00:00:00Z',
    ...overrides,
  }
}

function renderRow(pr_url: string) {
  return render(
    <ul>
      <TaskRow task={makeTask({ pr_url })} expanded onToggle={() => {}} />
    </ul>,
  )
}

describe('TaskRow PR link safety', () => {
  it('renders https PR links as-is', () => {
    renderRow('https://github.com/org/repo/pull/1')
    expect(screen.getByRole('link', { name: 'https://github.com/org/repo/pull/1' })).toHaveAttribute(
      'href',
      'https://github.com/org/repo/pull/1',
    )
  })

  it('neutralises javascript: PR links to #', () => {
    renderRow('javascript:alert(1)')
    expect(screen.getByRole('link', { name: 'javascript:alert(1)' })).toHaveAttribute('href', '#')
  })

  it('allows wbt: PR links via safeHref', () => {
    renderRow('wbt://internal-artifact/1')
    expect(screen.getByRole('link', { name: 'wbt://internal-artifact/1' })).toHaveAttribute(
      'href',
      'wbt://internal-artifact/1',
    )
  })
})

function renderTask(overrides: Partial<Task>) {
  return render(
    <ul>
      <TaskRow task={makeTask(overrides)} expanded={false} onToggle={() => {}} />
    </ul>,
  )
}

describe('TaskRow status badge', () => {
  // [F1224-161]
  it('pending is not on hold', () => {
    renderTask({ status: 'pending' })
    expect(screen.getByText('Pending')).toBeInTheDocument()
    expect(screen.queryByText('On Hold')).toBeNull()
  })

  // [F1224-161]
  it.each([
    ['in_progress', 'Active'],
    ['cancelled', 'Archived'],
    ['completed', 'Completed'],
  ] as const)('maps task statuses: %s', (status, label) => {
    renderTask({ status })
    expect(screen.getByText(label)).toBeInTheDocument()
  })
})

describe('TaskRow due date', () => {
  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  // [F1224-163]
  it('due date follows ui language', async () => {
    await i18next.changeLanguage('zh-TW')
    renderTask({ due_date: '2026-03-05T12:00:00Z' })
    expect(screen.getByText('3月5日')).toBeInTheDocument()

    await act(async () => {
      await i18next.changeLanguage('en')
    })
    expect(screen.getByText('Mar 5')).toBeInTheDocument()
  })
})
