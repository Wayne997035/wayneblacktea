import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  readSessionPointer,
  removeSessionPointer,
  removeSessionPointerIf,
  writeSessionPointer,
} from './sessionPointer'

const KEY = 'wbt.presence.session'
const ID = '11111111-2222-4333-8444-555555555555'
const OTHER = '99999999-2222-4333-8444-555555555555'

beforeEach(() => localStorage.clear())
afterEach(() => vi.restoreAllMocks())

// [F1224-414] how long the stored conversation id lives
describe('sessionPointer', () => {
  it('writes and reads the id under its key', () => {
    expect(readSessionPointer()).toBeNull()
    writeSessionPointer(ID)
    expect(localStorage.getItem(KEY)).toBe(ID)
    expect(readSessionPointer()).toBe(ID)
  })

  it('removes a stored value that is not a UUID', () => {
    for (const bad of ['', 'abc', `${ID}x`, '<script>']) {
      localStorage.setItem(KEY, bad)
      expect(readSessionPointer()).toBeNull()
      expect(localStorage.getItem(KEY)).toBeNull()
    }
  })

  it('removes only its own id, and always on sign-out', () => {
    writeSessionPointer(OTHER)
    removeSessionPointerIf(ID)
    removeSessionPointerIf(null)
    expect(localStorage.getItem(KEY)).toBe(OTHER)
    removeSessionPointerIf(OTHER)
    expect(localStorage.getItem(KEY)).toBeNull()
    writeSessionPointer(OTHER)
    removeSessionPointer()
    expect(localStorage.getItem(KEY)).toBeNull()
  })

  it('treats a throwing localStorage as empty', () => {
    const boom = () => {
      throw new Error('denied')
    }
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(boom)
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(boom)
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(boom)
    expect(readSessionPointer()).toBeNull()
    expect(() => writeSessionPointer(ID)).not.toThrow()
    expect(() => removeSessionPointerIf(ID)).not.toThrow()
    expect(() => removeSessionPointer()).not.toThrow()
  })
})
