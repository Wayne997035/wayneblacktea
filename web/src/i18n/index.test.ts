import { afterEach, describe, expect, it, vi } from 'vitest'
import en from './en.json'
import zhTW from './zh-TW.json'

// [F1214-05] <html lang> follows the interface language: on load (the
// language read back from localStorage) and after every switch, so screen
// readers and browser translation pick the right language.
describe('i18n <html lang>', () => {
  afterEach(() => {
    localStorage.removeItem('wbt-lang')
  })

  it('applies the saved language on load and every later change', async () => {
    // test-setup.ts already started i18next in 'en'; saving 'zh-TW' proves the
    // value comes from this module reading localStorage, not from that setup.
    localStorage.setItem('wbt-lang', 'zh-TW')
    document.documentElement.lang = 'xx'
    vi.resetModules()
    const { default: i18n } = await import('./index')

    await vi.waitFor(() => {
      expect(document.documentElement.lang).toBe('zh-TW')
    })

    await i18n.changeLanguage('en')
    expect(document.documentElement.lang).toBe('en')

    await i18n.changeLanguage('zh-TW')
    expect(document.documentElement.lang).toBe('zh-TW')
  })
})

// [F1224-169] Both languages offer the same keys. `_one` keys are English-only
// plural forms (Chinese has no singular form), so they are not compared.
function keysOf(node: object, prefix = ''): string[] {
  return Object.entries(node).flatMap(([k, v]) =>
    typeof v === 'object' && v !== null ? keysOf(v, `${prefix}${k}.`) : [`${prefix}${k}`],
  )
}

describe('i18n resources', () => {
  // [F1224-169]
  it('en and zh-TW have the same keys', () => {
    const comparable = (node: object) => keysOf(node).filter((k) => !k.endsWith('_one')).sort()
    expect(comparable(zhTW)).toEqual(comparable(en))
  })
})
