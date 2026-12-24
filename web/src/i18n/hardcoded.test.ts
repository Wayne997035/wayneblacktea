/**
 * [F1224-340] No English is written straight into the interface: it goes
 * through the locale files, or the Chinese interface shows it untranslated.
 *
 * Checked: JSX text, strings and templates rendered as JSX children, the
 * attributes in TEXT_ATTRIBUTES, object properties named `label` / `message`,
 * and the values of `*_LABELS` tables. Text that is first stored under any
 * other name and rendered later is not seen.
 */
import { describe, it, expect } from 'vitest'
import ts from 'typescript'

// Dynamic node:fs import for the same reason as index.css.test.ts.
const fsModule = 'node:fs'
const fs = (await import(/* @vite-ignore */ fsModule)) as {
  readFileSync(p: string, enc: 'utf8'): string
  readdirSync(p: string, o: { recursive: true; encoding: 'utf8' }): string[]
}

const TEXT_ATTRIBUTES = new Set(['aria-label', 'placeholder', 'title', 'alt', 'aria-description'])
const TEXT_PROPERTIES = new Set(['label', 'message'])

/** Compared with the whole string, never as a part of one. */
const ALLOWED = new Set([
  // Brand and proper names.
  'wayneblacktea',
  'CONTROL ROOM',
  'MCP',
  // Language codes on the language switch.
  'ZH',
  'EN',
  // Bilingual on purpose: whoever cannot read the current language needs it.
  '切換語言 / Switch language',
  // Model names (WorkspacePage).
  'Haiku 4.5',
  'Haiku 5.5',
  'Sonnet 4.6',
  'Opus 4.8',
])

const isEnglish = (text: string) => /[A-Za-z]{2,}/.test(text.replace(/&\w+;/g, ''))

/** Every string an expression can evaluate to, through ??, ||, &&, + and ?:. */
function literals(node: ts.Expression, found: (at: ts.Node, text: string) => void): void {
  if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
    found(node, node.text)
  } else if (ts.isTemplateExpression(node)) {
    found(node, [node.head.text, ...node.templateSpans.map((s) => s.literal.text)].join('…'))
    node.templateSpans.forEach((s) => literals(s.expression, found))
  } else if (ts.isConditionalExpression(node)) {
    literals(node.whenTrue, found)
    literals(node.whenFalse, found)
  } else if (ts.isBinaryExpression(node)) {
    const op = node.operatorToken.kind
    if (
      op === ts.SyntaxKind.QuestionQuestionToken ||
      op === ts.SyntaxKind.BarBarToken ||
      op === ts.SyntaxKind.PlusToken
    ) {
      literals(node.left, found)
      literals(node.right, found)
    } else if (op === ts.SyntaxKind.AmpersandAmpersandToken) {
      literals(node.right, found)
    }
  } else if (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node)
  ) {
    literals(node.expression, found)
  }
}

/** The values (not the keys) of a constant table, however deeply nested. */
function tableValues(node: ts.Expression, found: (at: ts.Node, text: string) => void): void {
  if (ts.isObjectLiteralExpression(node)) {
    node.properties.forEach((p) => ts.isPropertyAssignment(p) && tableValues(p.initializer, found))
  } else if (ts.isArrayLiteralExpression(node)) {
    node.elements.forEach((e) => tableValues(e, found))
  } else if (ts.isAsExpression(node) || ts.isSatisfiesExpression(node)) {
    tableValues(node.expression, found)
  } else {
    literals(node, found)
  }
}

/** "file:line text" for every hard-coded string in one source file. */
function findHardcoded(fileName: string, source: string): string[] {
  const file = ts.createSourceFile(
    fileName,
    source,
    ts.ScriptTarget.Latest,
    true,
    fileName.endsWith('.tsx') ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
  )
  const hits = new Set<string>()
  const report = (at: ts.Node, text: string) => {
    if (!isEnglish(text) || ALLOWED.has(text.trim())) return
    const line = file.getLineAndCharacterOfPosition(at.getStart()).line + 1
    hits.add(`${fileName}:${line} ${text.trim()}`)
  }
  const visit = (node: ts.Node, inStyle: boolean) => {
    const style = inStyle || (ts.isJsxElement(node) && node.openingElement.tagName.getText() === 'style')
    if (ts.isJsxText(node) && !style) report(node, node.text)
    if (ts.isJsxExpression(node) && node.expression && !ts.isJsxAttribute(node.parent) && !style) {
      literals(node.expression, report)
    }
    if (ts.isJsxAttribute(node) && TEXT_ATTRIBUTES.has(node.name.getText()) && node.initializer) {
      const value = ts.isJsxExpression(node.initializer) ? node.initializer.expression : node.initializer
      if (value) literals(value, report)
    }
    if (
      ts.isPropertyAssignment(node) &&
      (ts.isIdentifier(node.name) || ts.isStringLiteral(node.name)) &&
      TEXT_PROPERTIES.has(node.name.text)
    ) {
      literals(node.initializer, report)
    }
    if (ts.isVariableDeclaration(node) && node.name.getText().endsWith('_LABELS') && node.initializer) {
      tableValues(node.initializer, report)
    }
    ts.forEachChild(node, (child) => visit(child, style))
  }
  visit(file, false)
  return [...hits]
}

// [F1224-340]
describe('hard-coded English', () => {
  // [F1224-340] Positive control: an empty result below means nothing unless
  // the scanner is shown to report each kind of string.
  it('is found in every place the scanner covers', () => {
    const sample = `
      const KIND_LABELS = { a: 'Table value' }
      const toast = { message: error ?? 'Toast fallback' }
      const tab = { label: busy ? 'Busy tab' : t('idle') }
      export const View = ({ n }) => (
        <div aria-label="Close panel" title={open || 'Title fallback'}>
          Plain text
          {\`Rate \${n} stars\`}
          {n > 0 && 'Conditional child'}
          <p>MCP Automation Feed</p>
        </div>
      )
    `
    expect(findHardcoded('sample.tsx', sample).map((h) => h.replace(/^\S+ /, ''))).toEqual([
      'Table value',
      'Toast fallback',
      'Busy tab',
      'Close panel',
      'Title fallback',
      'Plain text',
      'Rate … stars',
      'Conditional child',
      'MCP Automation Feed',
    ])
  })

  // [F1224-340]
  it('lets through only whole allowed strings, translation calls and styles', () => {
    const sample = `
      export const View = () => (
        <div title={t('a.key')} className="flex gap">
          <style>{'.spin { color: red }'}</style>
          CONTROL ROOM
          <b>MCP</b>
          <i>&middot;</i>
        </div>
      )
    `
    expect(findHardcoded('sample.tsx', sample)).toEqual([])
  })

  // [F1224-340]
  it('is nowhere in web/src', () => {
    const sources = fs
      .readdirSync('src', { recursive: true, encoding: 'utf8' }) // cwd = web/ (vitest root)
      .filter((f) => /\.tsx?$/.test(f) && !/\.test\.tsx?$/.test(f))
    // Guard: a wrong directory would scan nothing and pass.
    expect(sources.length).toBeGreaterThan(100)
    expect(sources.flatMap((f) => findHardcoded(f, fs.readFileSync(`src/${f}`, 'utf8')))).toEqual([])
  })
})
