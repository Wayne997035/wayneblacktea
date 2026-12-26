/**
 * [F1224-160] Every <dialog> opens in the middle of the viewport: Tailwind
 * preflight sets margin: 0, so the rule has to restore margin: auto.
 * The file is read through a dynamic node:fs import for the same reason as
 * theme/lightContrast.test.ts (`?raw` is empty under vitest).
 */
import { describe, it, expect } from 'vitest'

const fsModule = 'node:fs'
const fs = (await import(/* @vite-ignore */ fsModule)) as {
  readFileSync(p: string, enc: 'utf8'): string
}
const css = fs.readFileSync('src/index.css', 'utf8') // cwd = web/ (vitest root)

describe('dialog styles', () => {
  // [F1224-160]
  it('centers dialogs', () => {
    const rule = /^dialog\s*\{([^}]*)\}/m.exec(css)?.[1] ?? ''
    expect(rule).toMatch(/(^|;|\s)margin:\s*auto\s*;/)
  })
})
