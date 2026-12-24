import { describe, expect, it } from 'vitest'
import { isPastDue, isUpcoming, taipeiDay } from './dueDate'

const at = (iso: string) => new Date(iso)

// [F1224-324] An all-day due date (exact UTC midnight) lasts until that day ends in Taipei.
describe('due date rule', () => {
  it.each([
    ['2026-12-24T00:00:00Z', '2026-12-24T01:00:00Z', false],
    ['2026-12-24T00:00:00Z', '2026-12-24T15:59:59Z', false],
    ['2026-12-24T00:00:00Z', '2026-12-24T16:00:00Z', true],
    ['2026-12-24T08:00:00+08:00', '2026-12-24T15:59:59Z', false],
    ['2026-12-24T08:00:00+08:00', '2026-12-24T16:00:00Z', true],
    ['2026-12-24T03:00:00Z', '2026-12-24T03:00:00Z', false],
    ['2026-12-24T03:00:00Z', '2026-12-24T03:00:01Z', true],
  ])('isPastDue(%s) at %s is %s', (due, now, past) => {
    expect(isPastDue(due, at(now))).toBe(past)
  })

  it('upcoming is false once due, and both are false for an unreadable date', () => {
    expect(isUpcoming('2026-12-24T00:00:00Z', at('2026-12-24T15:59:59Z'))).toBe(true)
    expect(isUpcoming('2026-12-24T00:00:00Z', at('2026-12-24T16:00:00Z'))).toBe(false)
    expect(isUpcoming('2026-12-24T03:00:00Z', at('2026-12-24T03:00:00Z'))).toBe(false)
    expect(isUpcoming('nope', at('2026-12-24T03:00:00Z'))).toBe(false)
    expect(isPastDue('nope', at('2026-12-24T03:00:00Z'))).toBe(false)
  })

  it('names the Taipei calendar day', () => {
    expect(taipeiDay(at('2026-12-24T15:59:59Z'))).toBe('2026-12-24')
    expect(taipeiDay(at('2026-12-24T16:00:00Z'))).toBe('2026-12-25')
  })
})
