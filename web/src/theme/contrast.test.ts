/**
 * [F1224-750] Every colour pair that carries text is readable (WCAG 2.2 SC 1.4.3,
 * 4.5:1) in both themes. The values are read from web/src/index.css (the @theme
 * block = dark and the default, the html.light block = overrides). The file is
 * read through a dynamic import for the reason given in lightContrast.test.ts.
 */
import { describe, it, expect } from 'vitest'

const fsModule = 'node:fs'
const fs = (await import(/* @vite-ignore */ fsModule)) as {
  readFileSync(p: string, enc: 'utf8'): string
}
const css = fs.readFileSync('src/index.css', 'utf8') // cwd = web/ (vitest root)

type Tokens = Record<string, string>
type Rgb = [number, number, number]
type Rgba = [number, number, number, number]

function tokensOf(source: string, opener: string): Tokens {
  const start = source.indexOf(opener)
  if (start === -1) throw new Error(`block ${opener} not found`)
  const open = source.indexOf('{', start)
  const block = source.slice(open + 1, source.indexOf('}', open))
  return Object.fromEntries(
    [...block.matchAll(/--color-([a-z0-9-]+)\s*:\s*([^;]+);/g)].map((m) => [m[1], m[2].trim()]),
  )
}

const dark = tokensOf(css, '@theme {')
const THEMES: [string, Tokens][] = [
  ['dark', dark],
  ['light', { ...dark, ...tokensOf(css, 'html.light {') }],
]

function parseColor(value: string | undefined): Rgba {
  if (value === undefined) throw new Error('colour token not defined')
  const hex = /^#([0-9a-f]{6})$/i.exec(value)
  if (hex) {
    const n = parseInt(hex[1], 16)
    return [(n >> 16) & 255, (n >> 8) & 255, n & 255, 1]
  }
  const rgba = /^rgba\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*([\d.]+)\s*\)$/.exec(value)
  if (rgba) return [Number(rgba[1]), Number(rgba[2]), Number(rgba[3]), Number(rgba[4])]
  throw new Error(`not a colour this test can read: ${value}`)
}

/** A translucent fill as it appears on top of an opaque colour. */
function over([r, g, b, a]: Rgba, under: Rgb): Rgb {
  return [r * a + under[0] * (1 - a), g * a + under[1] * (1 - a), b * a + under[2] * (1 - a)]
}

function luminance(rgb: Rgb): number {
  const [r, g, b] = rgb.map((c) => {
    const s = c / 255
    return s <= 0.03928 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4)
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}

function contrast(a: Rgb, b: Rgb): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

/** Text token, fill token, and the opaque token under a translucent fill. */
interface Pair {
  fg: string
  bg: string
  under?: string
}

const SURFACES = ['bg-card', 'bg-base', 'bg-hover', 'bg-input']

const onSurfaces = (fg: string, surfaces: string[]): Pair[] => surfaces.map((bg) => ({ fg, bg }))
const onFill = (fg: string, bg: string): Pair[] => SURFACES.map((under) => ({ fg, bg, under }))

const PAIRS: Pair[] = [
  ...[
    'text-primary', 'text-muted', 'accent-blue', 'accent-purple',
    'success', 'warning', 'accent-green', 'accent-violet',
  ].flatMap((fg) => onSurfaces(fg, SURFACES)),
  ...onSurfaces('error', ['bg-card', 'bg-base', 'bg-input', 'error-bg']),
  ...['source-article-bg', 'accent-blue-bg', 'accent-blue-tint'].flatMap((bg) => onFill('accent-blue', bg)),
  ...['til', 'bookmark', 'note', 'agent'].flatMap((s) => onFill(`source-${s}-text`, `source-${s}-bg`)),
  ...onFill('accent-green', 'accent-green-bg'),
  ...onFill('accent-violet', 'accent-violet-bg'),
  ...['active', 'on-hold', 'completed', 'archived'].map((s) => ({ fg: `status-${s}-text`, bg: `status-${s}-bg` })),
  { fg: 'warning', bg: 'status-on-hold-bg' },
  { fg: 'warning', bg: 'warning-bg' },
  { fg: 'accent-blue', bg: 'status-completed-bg' },
  { fg: 'success', bg: 'status-active-bg' },
  { fg: 'accent-purple', bg: 'accent-purple-bg' },
  { fg: 'accent-teal', bg: 'accent-teal-bg' },
  // Solid fills.
  ...['accent-blue', 'blue-hover', 'success', 'warning', 'error'].map((bg) => ({ fg: 'bg-base', bg })),
  ...[
    'rating-again', 'rating-hard', 'rating-good', 'rating-easy',
    'lang-go', 'lang-typescript', 'lang-java',
  ].map((bg) => ({ fg: 'white', bg })),
]

function ratio(tokens: Tokens, { fg, bg, under }: Pair): number {
  const fill = parseColor(tokens[bg])
  const shown = under ? over(fill, over(parseColor(tokens[under]), [0, 0, 0])) : over(fill, [0, 0, 0])
  if (!under && fill[3] !== 1) throw new Error(`translucent fill ${bg} needs a surface under it`)
  return contrast(over(parseColor(tokens[fg]), shown), shown)
}

describe('contrast of both themes', () => {
  // [F1224-750]
  it('every text colour is readable in both themes', () => {
    // Positive controls: the helper gives the known ratios, and the table is whole.
    expect(contrast([0, 0, 0], [255, 255, 255])).toBeCloseTo(21, 5)
    const rgb = (hex: string) => over(parseColor(hex), [0, 0, 0])
    expect(contrast(rgb('#5a7a94'), rgb('#e8edf2')).toFixed(2)).toBe('3.84')
    expect(PAIRS).toHaveLength(94)

    const unreadable = THEMES.flatMap(([theme, tokens]) =>
      PAIRS.flatMap((pair) => {
        let value = 0
        try {
          value = ratio(tokens, pair)
        } catch (err) {
          return [`${theme}: ${pair.fg} on ${pair.bg}: ${(err as Error).message}`]
        }
        if (value >= 4.5) return []
        const under = pair.under ? ` over ${pair.under}` : ''
        return [`${theme}: ${pair.fg} on ${pair.bg}${under} = ${value.toFixed(2)}`]
      }),
    )
    expect(unreadable).toEqual([])
  })

  // [F1224-776] The owner chose the brighter blue for buttons in the light theme, knowing
  // that their text stays under 4.5:1. So the pair is not in PAIRS; it is pinned here.
  it('buttons are filled with the blue the owner chose', () => {
    const fills = THEMES.map(([theme, tokens]) => [
      theme, tokens['accent-fill'], ratio(tokens, { fg: 'bg-base', bg: 'accent-fill' }).toFixed(2),
    ])
    expect(fills).toEqual([['dark', '#4fc3f7', '9.05'], ['light', '#0288d1', '3.49']])
  })

  // [F1224-776] Every other fill is a button or a selected tab. A style value may run
  // over several lines. [F1224-784]
  it('only marks without text are filled with the blue of links', () => {
    const sources = import.meta.glob<string>('../**/*.tsx', { query: '?raw', import: 'default', eager: true })
    expect(Object.keys(sources).length).toBeGreaterThan(100)
    const filled = Object.entries(sources).filter(
      ([name, text]) => !name.includes('.test.') && /background(:[^,;}]*| =[^,;}\n]*)'var\(--color-accent-blue\)'/.test(text),
    )
    expect(filled.map(([name]) => name).sort()).toEqual([
      '../components/dashboard/DueReviewsCard.tsx',
      '../components/decisions/DecisionEntry.tsx',
      '../components/gtd/GoalCard.tsx',
    ])
  })
})
