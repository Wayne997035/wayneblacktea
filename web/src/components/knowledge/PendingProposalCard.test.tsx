import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { render, screen } from '@testing-library/react'
import i18next from 'i18next'
import { PendingProposalCard } from './PendingProposalCard'
import type { PendingProposal, ProposalStatus } from '../../types/api'

const MINUTE = 60_000

function makeProposal(overrides: Partial<PendingProposal> = {}): PendingProposal {
  return {
    id: 'p1',
    type: 'concept',
    status: 'pending',
    payload: { title: '提案', content: '內容', tags: [] },
    proposed_by: null,
    created_at: '2026-01-01T00:00:00Z',
    resolved_at: null,
    ...overrides,
  }
}

function renderCard(proposal: PendingProposal) {
  return render(
    <PendingProposalCard
      proposal={proposal}
      onAccept={() => {}}
      onReject={() => {}}
      isPending={false}
      error={false}
      selected={false}
      onSelectChange={() => {}}
    />,
  )
}

// [F1224-163] The resolved line follows the interface language.
describe('PendingProposalCard resolved line in zh-TW', () => {
  beforeEach(async () => {
    await i18next.changeLanguage('zh-TW')
  })

  afterEach(async () => {
    await i18next.changeLanguage('en')
  })

  function resolved(status: ProposalStatus, msAgo: number) {
    renderCard(makeProposal({ status, resolved_at: new Date(Date.now() - msAgo).toISOString() }))
  }

  // [F1224-163]
  it.each([
    ['accepted just now', 'accepted', 5_000, '已接受 剛剛'],
    ['rejected just now', 'rejected', 5_000, '已拒絕 剛剛'],
    ['minutes', 'accepted', 5 * MINUTE, '已接受 5 分鐘前'],
    ['hours', 'accepted', 2 * 60 * MINUTE, '已接受 2 小時前'],
    ['days', 'rejected', 3 * 24 * 60 * MINUTE, '已拒絕 3 天前'],
  ] as const)('localises %s', (_name, status, msAgo, expected) => {
    resolved(status, msAgo)
    expect(screen.getByText(expected)).toBeInTheDocument()
    expect(screen.queryByText(/Accepted|Rejected|ago|just now/)).toBeNull()
  })
})

describe('PendingProposalCard tags', () => {
  const longTag = 'A'.repeat(50)

  // [F1224-165]
  it('clips long tag', () => {
    renderCard(makeProposal({ payload: { title: '提案', content: '內容', tags: [longTag] } }))
    const tag = screen.getByText(`#${longTag}`)
    expect(tag).toHaveClass('truncate', 'max-w-full')
    expect(tag).toHaveAttribute('title', `#${longTag}`)
  })

  // [F1224-165]
  it('no tags', () => {
    const { container } = renderCard(makeProposal())
    expect(screen.queryByText(/^#/)).toBeNull()
    expect(container.querySelector('.flex-wrap.gap-1.mb-2')).toBeNull()
  })
})
