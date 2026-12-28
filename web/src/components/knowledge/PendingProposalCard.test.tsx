import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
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

const typed = (type: string, payload: Record<string, unknown>) =>
  makeProposal({ type, payload } as unknown as Partial<PendingProposal>)

// [F1224-332] The review card shows what the reader is about to accept, for every type.
describe('PendingProposalCard content by type', () => {
  // [F1224-332]
  it('playbook is named by its trigger and shows its action', () => {
    renderCard(typed('playbook', { trigger_pattern: 'when the build breaks', action_template: 'read the log' }))
    const card = screen.getByRole('article', { name: 'when the build breaks' })
    expect(within(card).getByText('read the log')).toBeInTheDocument()
    expect(
      within(card).getByRole('checkbox', { name: 'Select proposal: when the build breaks' }),
    ).toBeInTheDocument()
    expect(card.querySelector('dialog p')).toHaveTextContent('when the build breaks')
  })

  // [F1224-332]
  it('decision shows the decision and its rationale', () => {
    renderCard(typed('decision', { title: 'D', decision: 'use X', rationale: 'because Y' }))
    expect(screen.getByText(/use X\s+because Y/)).toBeInTheDocument()
  })

  // [F1224-332]
  it('task shows its description', () => {
    renderCard(typed('task', { title: 'T', description: 'task text' }))
    expect(screen.getByText('task text')).toBeInTheDocument()
  })

  // [F1224-332]
  it.each([
    ['playbook', 'Playbook'],
    ['brand_new', 'Other'],
  ])('a %s without a title is named by its type', (type, name) => {
    renderCard(typed(type, {}))
    expect(screen.getByRole('article', { name })).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: `Select proposal: ${name}` })).toBeInTheDocument()
  })

  // [F1224-332]
  it('tags that are not a list of strings do not break the card', () => {
    renderCard(typed('brand_new', { title: 'N', tags: 'oops' }))
    // A second id: the card's title element is looked up by it.
    renderCard({ ...typed('brand_new', { title: 'M', tags: [{ a: 1 }, 'ok'] }), id: 'p2' })
    expect(screen.getByRole('article', { name: 'N' })).toBeInTheDocument()
    expect(within(screen.getByRole('article', { name: 'M' })).getByText('#ok')).toBeInTheDocument()
  })

  // [F1224-336] The card uses the expandable body, not its own clamped paragraph.
  it('long text on a card can be expanded', async () => {
    const user = userEvent.setup()
    renderCard(typed('concept', { title: 'C', content: 'line one\nline two' }))
    await user.click(screen.getByRole('button', { name: 'Show all' }))
    expect(screen.getByRole('button', { name: 'Show less' })).toHaveAttribute('aria-expanded', 'true')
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

// [F1224-641] A title with no spaces wraps instead of stretching the card.
describe('PendingProposalCard long title', () => {
  // [F1224-641]
  it('wraps a long unbroken title', () => {
    const title = 'internal/'.padEnd(120, 'a')
    const { container } = renderCard(makeProposal({ payload: { title, content: 'body', tags: [] } }))
    expect(container.querySelector('article h3')).toHaveTextContent(title)
    expect(container.querySelector('article h3')).toHaveClass('break-words')
    const inDialog = container.querySelector('dialog p')
    expect(inDialog).toHaveTextContent(title)
    expect(inDialog).toHaveClass('break-words')
  })
})

// [F1224-752] Accepting or rejecting is a save, not a read.
describe('PendingProposalCard failure', () => {
  it('a failed save says so', () => {
    render(
      <PendingProposalCard
        proposal={makeProposal()}
        onAccept={() => {}}
        onReject={() => {}}
        isPending={false}
        error
        selected={false}
        onSelectChange={() => {}}
      />,
    )
    expect(screen.getByRole('alert').textContent).toBe('Could not save. Try again.')
  })
})
