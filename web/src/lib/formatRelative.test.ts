// [F1224-163] Relative time follows the interface language.
import { describe, it, expect, beforeEach, afterEach } from 'vitest'
import i18next from 'i18next'
import { formatRelative } from './formatRelative'

beforeEach(async () => {
  await i18next.changeLanguage('zh-TW')
})

afterEach(async () => {
  await i18next.changeLanguage('en')
})

const ago = (ms: number) => new Date(Date.now() - ms)

describe('formatRelative in zh-TW', () => {
  // [F1224-163]
  it('localises just now', () => {
    expect(formatRelative(ago(5_000))).toBe('剛剛')
  })

  // [F1224-163]
  it('localises a unit phrase', () => {
    expect(formatRelative(ago(5 * 60_000))).toBe('5 分鐘前')
  })
})
