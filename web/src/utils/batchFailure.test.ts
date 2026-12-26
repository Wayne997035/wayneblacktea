// [F1224-642] Backend batch errors map to a translated reason; the raw text is never shown.
import { describe, it, expect } from 'vitest'
import { batchFailureKey, confirmFailureKey } from './batchFailure'
import { ApiError } from '../lib/api'

describe('batchFailureKey', () => {
  // [F1224-642]
  it.each([
    ['project name already exists', 'projectNameTaken'],
    ['goal not found', 'goalMissing'],
    ['not found or already resolved', 'alreadyResolved'],
    // [F1224-699]
    ['concept no longer exists', 'conceptMissing'],
    ['concept status already changed', 'conceptChanged'],
    ['internal error', 'other'],
    ['', 'other'],
    [undefined, 'other'],
    ['Goal not found', 'other'],
  ] as const)('maps the known reasons: %j', (error, reason) => {
    expect(batchFailureKey(error)).toBe(`knowledge.proposals.batchFailure.${reason}`)
  })
})

describe('confirmFailureKey', () => {
  const refused = (error: string) => new ApiError(409, `409: {"error":"${error}"}`)

  // [F1224-699]
  it('confirmFailureKey reads the reason of a single failure', () => {
    for (const [error, reason] of [
      ['concept no longer exists', 'conceptMissing'],
      ['concept status already changed', 'conceptChanged'],
      ['proposal already resolved', 'alreadyResolved'],
      ['proposal not found or already resolved', 'alreadyResolved'],
      ['proposal not found', 'alreadyResolved'],
    ]) {
      expect(confirmFailureKey(refused(error))).toBe(`knowledge.proposals.batchFailure.${reason}`)
    }

    expect(confirmFailureKey(refused('something else'))).toBeUndefined()
    expect(confirmFailureKey(new ApiError(502, '502: <html>{bad gateway}</html>'))).toBeUndefined()
    expect(confirmFailureKey(new ApiError(500, '500: '))).toBeUndefined()
    expect(confirmFailureKey(new ApiError(409, '409: {"error":7}'))).toBeUndefined()
    expect(confirmFailureKey(new ApiError(409, '409: null'))).toBeUndefined()
    expect(confirmFailureKey(new Error(refused('concept no longer exists').message))).toBeUndefined()
    expect(confirmFailureKey(null)).toBeUndefined()
  })
})
