/**
 * [F1207-65] The anti-FOUC script must be a same-origin file (CSP script-src
 * 'self' blocks inline script) that is loaded synchronously in <head>.
 */
import { describe, it, expect, beforeEach, vi } from 'vitest'
import themeInitSrc from '../../public/theme-init.js?raw'
import indexHtmlRaw from '../../index.html?raw'

// Strip HTML comments: the explanatory comment in index.html may mention
// script / file names and must not pollute the assertions.
const html = indexHtmlRaw.replace(/<!--[\s\S]*?-->/g, '')

function runThemeInit(): void {
  new Function(themeInitSrc)()
}

describe('F1207-65 theme-init.js', () => {
  beforeEach(() => {
    document.documentElement.className = ''
    localStorage.clear()
    vi.restoreAllMocks()
  })

  it('F1207-65 theme-init.js is non-empty source', () => {
    expect(themeInitSrc.trim().length).toBeGreaterThan(0)
  })

  it('F1207-65 theme-init.js adds html.light when wbt-theme is light', () => {
    localStorage.setItem('wbt-theme', 'light')
    runThemeInit()
    expect(document.documentElement.classList.contains('light')).toBe(true)
  })

  it('F1207-65 theme-init.js leaves html dark for dark or missing key', () => {
    localStorage.setItem('wbt-theme', 'dark')
    runThemeInit()
    expect(document.documentElement.classList.contains('light')).toBe(false)

    localStorage.clear()
    runThemeInit()
    expect(document.documentElement.classList.contains('light')).toBe(false)
  })

  it('F1207-65 theme-init.js swallows storage errors', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('storage blocked')
    })
    expect(() => runThemeInit()).not.toThrow()
    expect(document.documentElement.classList.contains('light')).toBe(false)
  })
})

describe('F1207-65 index.html', () => {
  it('F1207-65 index.html has no inline script (CSP script-src self)', () => {
    const tags = html.match(/<script\b[^>]*>/g) ?? []
    expect(tags.length).toBeGreaterThanOrEqual(2)
    for (const tag of tags) {
      expect(tag, 'every script tag needs a src').toMatch(/\ssrc="[^"]+"/)
    }
    // No script body between an opening and closing tag.
    expect(html).not.toMatch(/<script\b[^>]*>\s*(?!<\/script>)\S/)
  })

  it('F1207-65 index.html loads theme-init.js synchronously in head', () => {
    const tag = '<script src="/theme-init.js"></script>'
    const headEnd = html.indexOf('</head>')
    const tagAt = html.indexOf(tag)
    const moduleAt = html.indexOf('type="module"')
    expect(tagAt).toBeGreaterThan(-1)
    expect(tagAt).toBeLessThan(headEnd)
    expect(tagAt).toBeLessThan(moduleAt)
    // The exact tag has no type/defer/async attribute.
    expect(html.match(/<script[^>]*theme-init\.js[^>]*>/)?.[0]).toBe('<script src="/theme-init.js">')
  })
})
