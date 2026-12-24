// [F1224-163] The interface language, not the browser language, drives dates.
import { describe, it, expect, vi, afterEach } from 'vitest'
import i18next from 'i18next'
import { uiLocale } from './locale'

afterEach(async () => {
  vi.restoreAllMocks()
  await i18next.changeLanguage('en')
})

function setBrowserLanguage(lang: string) {
  vi.spyOn(window.navigator, 'language', 'get').mockReturnValue(lang)
  vi.spyOn(window.navigator, 'languages', 'get').mockReturnValue([lang])
}

describe('uiLocale', () => {
  // [F1224-163]
  it('follows i18n not navigator', async () => {
    setBrowserLanguage('en-US')
    await i18next.changeLanguage('zh-TW')
    expect(uiLocale()).toBe('zh-TW')

    setBrowserLanguage('zh-TW')
    await i18next.changeLanguage('en')
    expect(uiLocale()).toBe('en')
  })
})
