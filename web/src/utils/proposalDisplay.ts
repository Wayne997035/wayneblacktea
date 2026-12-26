// [F1224-330] The one place that maps a proposal type to its style, name, title and body.
import type { TFunction } from 'i18next'
import type { PendingProposal, ProposalPayload, ProposalType } from '../types/api'

export interface ProposalStyle {
  bg: string
  color: string
}

// Used for any type this build does not know yet.
const NEUTRAL: ProposalStyle = { bg: 'var(--color-bg-hover)', color: 'var(--color-text-muted)' }
const PLAYBOOK: ProposalStyle = { bg: 'var(--color-accent-purple-bg)', color: 'var(--color-accent-purple)' }

// The list page badge and the dashboard chip have always used different colours.
// A Map, not an object: a type such as "constructor" must miss. [F0925-25]
const BADGE_STYLES = new Map<string, ProposalStyle>([
  ['goal', { bg: 'var(--color-status-active-bg)', color: 'var(--color-status-active-text)' }],
  ['project', { bg: 'var(--color-status-on-hold-bg)', color: 'var(--color-status-on-hold-text)' }],
  ['task', { bg: 'var(--color-status-archived-bg)', color: 'var(--color-status-archived-text)' }],
  ['concept', { bg: 'var(--color-accent-blue-bg)', color: 'var(--color-accent-blue)' }],
  ['concept_status', { bg: 'var(--color-accent-blue-bg)', color: 'var(--color-accent-blue)' }],
  ['knowledge', { bg: 'var(--color-status-completed-bg)', color: 'var(--color-status-completed-text)' }],
  ['decision', { bg: 'var(--color-status-on-hold-bg)', color: 'var(--color-status-on-hold-text)' }],
  ['playbook', PLAYBOOK],
])

const CHIP_STYLES = new Map<string, ProposalStyle>([
  ['goal', { bg: 'var(--color-status-active-bg)', color: 'var(--color-success)' }],
  ['project', { bg: 'var(--color-accent-purple-bg)', color: 'var(--color-accent-purple)' }],
  ['task', { bg: 'var(--color-status-on-hold-bg)', color: 'var(--color-warning)' }],
  ['concept', { bg: 'var(--color-bg-hover)', color: 'var(--color-accent-blue)' }],
  ['concept_status', { bg: 'var(--color-bg-hover)', color: 'var(--color-accent-blue)' }],
  ['knowledge', { bg: 'var(--color-accent-teal-bg)', color: 'var(--color-accent-teal)' }],
  ['decision', { bg: 'var(--color-status-on-hold-bg)', color: 'var(--color-status-on-hold-text)' }],
  ['playbook', PLAYBOOK],
])

/** Display order of the known types. */
export const PROPOSAL_TYPE_ORDER: ProposalType[] = [
  'goal', 'project', 'task', 'concept', 'concept_status', 'knowledge', 'decision', 'playbook',
]

export function isKnownProposalType(type: string): type is ProposalType {
  return BADGE_STYLES.has(type)
}

export function proposalBadgeStyle(type: string): ProposalStyle {
  return BADGE_STYLES.get(type) ?? NEUTRAL
}

export function proposalChipStyle(type: string): ProposalStyle {
  return CHIP_STYLES.get(type) ?? NEUTRAL
}

/** i18n key of a type name: "group" is the plural heading, "single" labels one proposal. */
export function proposalTypeKey(type: string, form: 'group' | 'single'): string {
  const namespace = form === 'group' ? 'proposals.types' : 'proposals.typeSingle'
  return `${namespace}.${isKnownProposalType(type) ? type : 'other'}`
}

// The payload is model-written: anything that is not a string counts as absent.
function field(proposal: PendingProposal, key: keyof ProposalPayload): string {
  const value: unknown = (proposal.payload as ProposalPayload | null | undefined)?.[key]
  return typeof value === 'string' ? value : ''
}

export function proposalTitle(proposal: PendingProposal): string {
  return field(proposal, proposal.type === 'playbook' ? 'trigger_pattern' : 'title')
}

// [F1224-698] What would change, why, and the review count at the time. The status is
// checked before it becomes part of a translation key.
function conceptStatusBody(proposal: PendingProposal, t: TFunction): string {
  const status = field(proposal, 'new_status')
  if (status !== 'mastered' && status !== 'not_helpful') return ''
  const lines = [t(`proposals.conceptStatus.change.${status}`), t(`proposals.conceptStatus.why.${status}`)]
  const count: unknown = proposal.payload.review_count
  if (typeof count === 'number' && Number.isInteger(count) && count >= 0) {
    lines.push(t('proposals.conceptStatus.reviews', { count }))
  }
  return lines.join('\n')
}

export function proposalBody(proposal: PendingProposal, t: TFunction): string {
  switch (proposal.type) {
    case 'concept_status':
      return conceptStatusBody(proposal, t)
    case 'playbook':
      return field(proposal, 'action_template')
    case 'task':
    case 'goal':
    case 'project':
      return field(proposal, 'description')
    case 'decision':
      return [field(proposal, 'decision'), field(proposal, 'rationale')].filter(Boolean).join('\n\n')
    case 'concept':
    case 'knowledge':
      return field(proposal, 'content')
    default:
      return field(proposal, 'content') || field(proposal, 'description')
  }
}
