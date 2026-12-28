// [F1224-330] Style, name, title and body of every proposal type come from one module.
import { describe, it, expect } from 'vitest'
import i18next from 'i18next'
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
    expect(proposalBody(make(type, payload), i18next.t)).toBe(body)
  })

  // [F1224-330]
  it('decision without rationale shows the decision alone', () => {
    expect(proposalBody(make('decision', { decision: 'use X' }), i18next.t)).toBe('use X')
  })

  // [F1224-330]
  it.each(['brand_new', 'constructor'])('unknown type %s falls back to content, then description', (type) => {
    expect(proposalTitle(make(type, { title: 'N' }))).toBe('N')
    expect(proposalBody(make(type, { content: 'c', description: 'd' }), i18next.t)).toBe('c')
    expect(proposalBody(make(type, { description: 'd' }), i18next.t)).toBe('d')
    expect(proposalBody(make(type, {}), i18next.t)).toBe('')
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
    expect(proposalBody(p, i18next.t)).toBe('')
  })

  // [F1224-330]
  it.each([...PROPOSAL_TYPE_ORDER, 'brand_new'])('%s with missing fields or no payload does not throw', (type) => {
    for (const payload of [{}, null, undefined, 'text']) {
      expect(proposalTitle(make(type, payload))).toBe('')
      expect(proposalBody(make(type, payload), i18next.t)).toBe('')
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
      concept_status: 'Concept status changes',
    })
    expect(en.proposals.typeSingle).toEqual({
      goal: 'Goal', project: 'Project', task: 'Task', concept: 'Concept',
      knowledge: 'Knowledge', decision: 'Decision', playbook: 'Playbook', other: 'Other',
      concept_status: 'Concept status',
    })
    const zh = {
      goal: '目標', project: '專案', task: '任務', concept: '概念',
      knowledge: '知識', decision: '決策', playbook: '做事慣例', other: '其他',
      concept_status: '概念狀態',
    }
    expect(zhTW.proposals.types).toEqual(zh)
    expect(zhTW.proposals.typeSingle).toEqual(zh)
  })
})

// [F1224-698] A status suggestion reads as three lines, in the interface language.
describe('proposalDisplay concept status', () => {
  const example = {
    source_entity_id: '7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11',
    title: '遺忘曲線',
    new_status: 'mastered',
    review_count: 12,
  }
  const body = (payload: unknown) => proposalBody(make('concept_status', payload), i18next.t)

  // [F1224-698]
  it('a status suggestion says what changes, why and how often it was reviewed', async () => {
    const once = { ...example, new_status: 'not_helpful', review_count: 1 }
    try {
      expect(body(example)).toBe(
        'Suggests marking it "Mastered". Accept and it leaves your reviews.\n' +
          'The AI thinks you already know this concept.\n' +
          'Reviewed 12 times when this was suggested.',
      )
      expect(body(once)).toBe(
        'Suggests marking it "Not helpful". Accept and it leaves your reviews.\n' +
          'The AI thinks this card is too vague or not helpful.\n' +
          'Reviewed 1 time when this was suggested.',
      )
      await i18next.changeLanguage('zh-TW')
      expect(body(example)).toBe(
        '建議改成「已熟練」，同意後不再排進複習。\nAI 認為你已經學會這個概念。\n提出建議時已複習 12 次。',
      )
      expect(body(once)).toBe(
        '建議改成「沒幫助」，同意後不再排進複習。\nAI 認為這張卡太模糊或沒有幫助。\n提出建議時已複習 1 次。',
      )
    } finally {
      await i18next.changeLanguage('en')
    }

    for (const review_count of ['12', -1, 1.5, undefined]) {
      expect(body({ ...example, review_count }).split('\n')).toEqual([
        'Suggests marking it "Mastered". Accept and it leaves your reviews.',
        'The AI thinks you already know this concept.',
      ])
    }
    for (const new_status of ['active', 'constructor', 7, undefined]) {
      expect(body({ ...example, new_status })).toBe('')
    }
    expect(proposalBadgeStyle('concept_status')).toEqual(proposalBadgeStyle('concept'))
    expect(proposalChipStyle('concept_status')).toEqual(proposalChipStyle('concept'))
  })
})
