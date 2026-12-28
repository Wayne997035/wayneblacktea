import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { formatDueDate } from './dateFormat'

// [F1224-342] A due date must read the same in every browser timezone.
describe('formatDueDate west of Taipei', () => {
  beforeEach(() => {
    vi.stubEnv('TZ', 'America/Los_Angeles')
    // Guard: without the zone switch in effect these cases would prove nothing.
    expect(new Date('2026-12-24T00:00:00Z').getTimezoneOffset()).toBe(480)
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(new Date('2026-03-05T04:00:00Z')) // Taipei noon, 5 March
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllEnvs()
  })

  // [F1224-342]
  it('keeps the UTC day of an all-day due date', () => {
    expect(formatDueDate('2026-12-24T00:00:00Z', { relative: false })).toBe('Dec 24')
  })

  // [F1224-342]
  it('uses the Taipei day of a timed due date', () => {
    expect(formatDueDate('2026-12-24T17:00:00Z', { relative: false })).toBe('Dec 25')
  })

  // [F1224-342]
  it('adds the year on request', () => {
    expect(formatDueDate('2026-12-24T17:00:00Z', { relative: false, year: true })).toBe('Dec 25, 2026')
  })

  // [F1224-342]
  it('counts today and tomorrow from the Taipei day', () => {
    expect(formatDueDate('2026-03-05T10:00:00Z')).toBe('Today')
    expect(formatDueDate('2026-03-06T00:00:00Z')).toBe('Tomorrow')
    expect(formatDueDate('2026-03-05T17:00:00Z')).toBe('Tomorrow')
    expect(formatDueDate('2026-03-07T00:00:00Z')).toBe('Mar 7')
  })

  // [F1224-342]
  it('returns an empty string for an unreadable date', () => {
    expect(formatDueDate('not a date')).toBe('')
  })
})
