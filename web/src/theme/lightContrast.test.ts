/**
 * [F1207-61] [F1207-62] [F1207-63] WCAG AA contrast of the light theme.
 *
 * Parses web/src/index.css directly (the @theme block = :root tokens, the
 * html.light block = overrides) and checks the token values the screen really
 * uses. `index.css?raw` is an empty string under vitest and a static
 * `node:fs` import fails `tsc -b` (no @types/node), hence the dynamic import.
 * Runs under the default jsdom environment: the project setup file needs
 * HTMLDialogElement, so the node environment pragma is not usable; the file is
 * therefore read by a path relative to the vitest root (web/); import.meta.url
 * is not a file: URL under jsdom.
 */
import { describe, it, expect } from 'vitest'

const fsModule = 'node:fs'
const fs = (await import(/* @vite-ignore */ fsModule)) as {
  readFileSync(p: string, enc: 'utf8'): string
}
const css = fs.readFileSync('src/index.css', 'utf8') // cwd = web/ (vitest root)

function blockOf(source: string, opener: string): string {
  const start = source.indexOf(opener)
  if (start === -1) return ''
  const open = source.indexOf('{', start)
  const close = source.indexOf('}', open)
  return source.slice(open + 1, close)
}

function parseTokens(block: string): Record<string, string> {
  const out: Record<string, string> = {}
  const re = /(--[a-z0-9-]+)\s*:\s*([^;]+);/g
  let m: RegExpExecArray | null
  while ((m = re.exec(block)) !== null) {
    out[m[1]] = m[2].trim()
  }
  return out
}

const rootTokens = parseTokens(blockOf(css, '@theme {'))
const lightTokens = parseTokens(blockOf(css, 'html.light {'))

function lightToken(name: string): string {
  const v = lightTokens[name] ?? rootTokens[name]
  if (v === undefined) throw new Error(`token ${name} not found`)
  return v
}

function hexToRgb(hex: string): [number, number, number] {
  const m = /^#([0-9a-f]{6})$/i.exec(hex)
  if (!m) throw new Error(`not a 6-digit hex: ${hex}`)
  const n = parseInt(m[1], 16)
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255]
}

function luminance(hex: string): number {
  const [r, g, b] = hexToRgb(hex).map((c) => {
    const s = c / 255
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4)
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrast(fg: string, bg: string): number {
  const a = luminance(fg)
  const b = luminance(bg)
  const [hi, lo] = a >= b ? [a, b] : [b, a]
  return (hi + 0.05) / (lo + 0.05)
}

const LIGHT_SURFACES = [
  '--color-bg-card',
  '--color-bg-base',
  '--color-bg-hover',
  '--color-bg-input',
] as const

describe('lightContrast parser sanity and positive controls', () => {
  it('parses enough tokens (an empty parse must not go green)', () => {
    expect(Object.keys(rootTokens).length).toBeGreaterThanOrEqual(20)
    expect(Object.keys(lightTokens).length).toBeGreaterThanOrEqual(15)
  })

  it('positive control: contrast helper reproduces 21:1 and the measured 3.22:1', () => {
    expect(contrast('#000000', '#ffffff')).toBeCloseTo(21, 5)
    expect(contrast('#f44336', '#fdecea').toFixed(2)).toBe('3.22')
  })
})

describe('F1207-61 light --color-error', () => {
  it('F1207-61 light --color-error >= 4.5 on error-bg and every light bg token', () => {
    const fg = lightToken('--color-error')
    const bgs = ['--color-error-bg', ...LIGHT_SURFACES]
    for (const bg of bgs) {
      expect(contrast(fg, lightToken(bg)), `${fg} on ${bg}`).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('F1207-61 white text on light --color-error >= 4.5 (Toast, ImportanceBadge)', () => {
    expect(contrast('#ffffff', lightToken('--color-error'))).toBeGreaterThanOrEqual(4.5)
  })

  it('F1207-61 dark --color-error unchanged', () => {
    expect(rootTokens['--color-error']).toBe('#f44336')
    expect(rootTokens['--color-error-bg']).toBe('#2e0a0a')
  })
})

describe('F1207-62 light on-hold-text', () => {
  it('F1207-62 light on-hold-text >= 4.5 on on-hold-bg', () => {
    expect(
      contrast(lightToken('--color-status-on-hold-text'), lightToken('--color-status-on-hold-bg')),
    ).toBeGreaterThanOrEqual(4.5)
  })

  it('F1207-62 light on-hold-text >= 4.5 on every light bg token', () => {
    const fg = lightToken('--color-status-on-hold-text')
    for (const bg of LIGHT_SURFACES) {
      expect(contrast(fg, lightToken(bg)), `${fg} on ${bg}`).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('F1207-62 dark on-hold-text unchanged', () => {
    expect(rootTokens['--color-status-on-hold-text']).toBe('#ff9800')
  })
})

describe('F1207-63 light warning tokens', () => {
  it('F1207-63 light warning on light warning-bg >= 4.5', () => {
    expect(
      contrast(lightToken('--color-warning'), lightToken('--color-warning-bg')),
    ).toBeGreaterThanOrEqual(4.5)
  })

  it('F1207-63 light warning >= 4.5 on every light bg token', () => {
    const fg = lightToken('--color-warning')
    const bgs = [...LIGHT_SURFACES, '--color-status-on-hold-bg']
    for (const bg of bgs) {
      expect(contrast(fg, lightToken(bg)), `${fg} on ${bg}`).toBeGreaterThanOrEqual(4.5)
    }
  })

  it('F1207-63 light warning-bg is a light fill', () => {
    expect(luminance(lightToken('--color-warning-bg'))).toBeGreaterThan(0.5)
  })

  it('F1207-63 ImportanceBadge 2 text on light warning >= 4.5', () => {
    expect(
      contrast(lightToken('--color-bg-base'), lightToken('--color-warning')),
    ).toBeGreaterThanOrEqual(4.5)
  })

  it('F1207-63 dark warning tokens unchanged', () => {
    expect(rootTokens['--color-warning']).toBe('#ff9800')
    expect(rootTokens['--color-warning-bg']).toBe('#3d1f00')
  })
})
