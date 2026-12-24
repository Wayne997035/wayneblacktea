// [F1224-330] Style, name, title and body of every proposal type come from one module.
import { describe, it, expect } from 'vitest'
import {
  PROPOSAL_TYPE_ORDER,
  isKnownProposalType,
  proposalBadgeStyle,
  proposalBody,
  proposalChipStyle,
  proposalTitle,
  proposalTypeKey,
} from './proposalDisplay'
import type { PendingProposal } from '../types/api'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

const NEUTRAL = { bg: 'var(--color-bg-hover)', color: 'var(--color-text-muted)' }
const PLAYBOOK = { bg: 'var(--color-accent-purple-bg)', color: 'var(--color-accent-purple)' }

function make(type: string, payload: unknown): PendingProposal {
  return { type, payload } as unknown as PendingProposal
}

// Payload shapes as the producers write them.
const CASES: [string, unknown, string, string][] = [
  ['goal', { title: 'G', description: 'goal text' }, 'G', 'goal text'],
  ['project', { name: 'p', title: 'P', description: 'project text' }, 'P', 'project text'],
  ['task', { title: 'T', description: 'task text' }, 'T', 'task text'],
  ['concept', { title: 'C', content: 'concept text' }, 'C', 'concept text'],
  ['knowledge', { title: 'K', content: 'knowledge text' }, 'K', 'knowledge text'],
  ['decision', { title: 'D', decision: 'use X', rationale: 'because Y' }, 'D', 'use X\n\nbecause Y'],
  [
    'playbook',
    { trigger_pattern: 'when Z', action_template: 'do W', source_decision_ids: ['a'] },
    'when Z',
    'do W',
  ],
]

describe('proposalDisplay title and body', () => {
  // [F1224-330]
  it.each(CASES)('%s', (type, payload, title, body) => {
    expect(proposalTitle(make(type, payload))).toBe(title)
    expect(proposalBody(make(type, payload))).toBe(body)
  })

  // [F1224-330]
  it('decision without rationale shows the decision alone', () => {
    expect(proposalBody(make('decision', { decision: 'use X' }))).toBe('use X')
  })

  // [F1224-330]
  it.each(['brand_new', 'constructor'])('unknown type %s falls back to content, then description', (type) => {
    expect(proposalTitle(make(type, { title: 'N' }))).toBe('N')
    expect(proposalBody(make(type, { content: 'c', description: 'd' }))).toBe('c')
    expect(proposalBody(make(type, { description: 'd' }))).toBe('d')
    expect(proposalBody(make(type, {}))).toBe('')
  })

  // [F1224-330]
  it.each(PROPOSAL_TYPE_ORDER)('%s with object or number fields gives empty strings', (type) => {
    const bad = { a: 1 }
    const p = make(type, {
      title: bad,
      content: 7,
      description: bad,
      decision: bad,
      rationale: 7,
      trigger_pattern: bad,
      action_template: 7,
    })
    expect(proposalTitle(p)).toBe('')
    expect(proposalBody(p)).toBe('')
  })

  // [F1224-330]
  it.each([...PROPOSAL_TYPE_ORDER, 'brand_new'])('%s with missing fields or no payload does not throw', (type) => {
    for (const payload of [{}, null, undefined, 'text']) {
      expect(proposalTitle(make(type, payload))).toBe('')
      expect(proposalBody(make(type, payload))).toBe('')
    }
  })
})

describe('proposalDisplay styles', () => {
  // Colour values of the two screens at 095596d.
  // [F1224-330]
  it.each([
    ['goal', ['status-active-bg', 'status-active-text'], ['status-active-bg', 'success']],
    ['project', ['status-on-hold-bg', 'status-on-hold-text'], ['accent-purple-bg', 'accent-purple']],
    ['task', ['status-archived-bg', 'status-archived-text'], ['status-on-hold-bg', 'warning']],
    ['concept', ['accent-blue-bg', 'accent-blue'], ['bg-hover', 'accent-blue']],
    ['knowledge', ['status-completed-bg', 'status-completed-text'], ['accent-teal-bg', 'accent-teal']],
    ['decision', ['status-on-hold-bg', 'status-on-hold-text'], ['status-on-hold-bg', 'status-on-hold-text']],
  ])('%s keeps its badge and chip colours', (type, badge, chip) => {
    const style = ([bg, color]: string[]) => ({ bg: `var(--color-${bg})`, color: `var(--color-${color})` })
    expect(proposalBadgeStyle(type)).toEqual(style(badge))
    expect(proposalChipStyle(type)).toEqual(style(chip))
  })

  // [F1224-330]
  it('playbook has its own colours', () => {
    expect(proposalBadgeStyle('playbook')).toEqual(PLAYBOOK)
    expect(proposalChipStyle('playbook')).toEqual(PLAYBOOK)
  })

  // [F1224-330]
  it.each(['brand_new', 'constructor', '__proto__', 'toString'])('%s is neutral', (type) => {
    expect(proposalBadgeStyle(type)).toEqual(NEUTRAL)
    expect(proposalChipStyle(type)).toEqual(NEUTRAL)
    expect(isKnownProposalType(type)).toBe(false)
  })
})

describe('proposalDisplay names', () => {
  // [F1224-330]
  it('keys a known type to itself and anything else to other', () => {
    expect(proposalTypeKey('task', 'single')).toBe('proposals.typeSingle.task')
    expect(proposalTypeKey('task', 'group')).toBe('proposals.types.task')
    expect(proposalTypeKey('constructor', 'single')).toBe('proposals.typeSingle.other')
    expect(proposalTypeKey('other', 'group')).toBe('proposals.types.other')
  })

  // [F1224-330]
  it('both languages name every type, plural for groups and singular for one item', () => {
    expect(en.proposals.types).toEqual({
      goal: 'Goals', project: 'Projects', task: 'Tasks', concept: 'Concepts',
      knowledge: 'Knowledge', decision: 'Decisions', playbook: 'Playbooks', other: 'Other',
    })
    expect(en.proposals.typeSingle).toEqual({
      goal: 'Goal', project: 'Project', task: 'Task', concept: 'Concept',
      knowledge: 'Knowledge', decision: 'Decision', playbook: 'Playbook', other: 'Other',
    })
    const zh = {
      goal: '目標', project: '專案', task: '任務', concept: '概念',
      knowledge: '知識', decision: '決策', playbook: '做事慣例', other: '其他',
    }
    expect(zhTW.proposals.types).toEqual(zh)
    expect(zhTW.proposals.typeSingle).toEqual(zh)
  })
})
