// [F1224-642] Backend batch errors map to a translated reason; the raw text is never shown.
import { describe, it, expect } from 'vitest'
import { batchFailureKey } from './batchFailure'

describe('batchFailureKey', () => {
  // [F1224-642]
  it.each([
    ['project name already exists', 'projectNameTaken'],
    ['goal not found', 'goalMissing'],
    ['not found or already resolved', 'alreadyResolved'],
    ['internal error', 'other'],
    ['', 'other'],
    [undefined, 'other'],
    ['Goal not found', 'other'],
  ] as const)('maps the known reasons: %j', (error, reason) => {
    expect(batchFailureKey(error)).toBe(`knowledge.proposals.batchFailure.${reason}`)
  })
})
