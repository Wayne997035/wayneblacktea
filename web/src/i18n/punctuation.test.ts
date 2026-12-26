// [F1224-706] Traditional Chinese text uses full-width punctuation.
import { describe, it, expect } from 'vitest'
import zhTW from './zh-TW.json'

const CHINESE = '[\\u3400-\\u9fff\\u3000-\\u303f\\uff00-\\uff60]'
const MARK = '(?:[,;:!?()]|\\.\\.\\.)'
const TOUCHING = new RegExp(`${CHINESE}${MARK}|${MARK}${CHINESE}`)

/** True when a Chinese sentence has a half-width mark right next to Chinese. */
function hasHalfWidth(sentence: string): boolean {
  if (!new RegExp(CHINESE).test(sentence)) return false
  // What a placeholder stands for is part of the Chinese sentence.
  return TOUCHING.test(sentence.replace(/\{\{[^}]*\}\}/g, '中'))
}

function offenders(node: object, prefix = ''): string[] {
  return Object.entries(node).flatMap(([key, value]) => {
    const path = prefix ? `${prefix}.${key}` : key
    if (typeof value === 'string') return hasHalfWidth(value) ? [path] : []
    return offenders(value as object, path)
  })
}

describe('zh-TW punctuation', () => {
  // [F1224-706]
  it('Traditional Chinese uses full-width punctuation', () => {
    const bad = [
      '失敗,請重試', '甲;乙', '狀態:', '太好了!', '這是什麼?', '降級(使用備援中', '備援中)', '載入中...',
      '{{provider}}({{model}})失敗', '失敗:{{reason}}', 'MB,請重試',
    ]
    const good = [
      '失敗，請重試。', '（使用備援中）', '載入中…', '晚上 23:00 提醒', '超過 4,000 字',
      '請開 https://example.com/?a=1 查看', 'Retry, please...', '{{done}}:{{total}}',
    ]
    for (const sentence of bad) expect(hasHalfWidth(sentence), sentence).toBe(true)
    for (const sentence of good) expect(hasHalfWidth(sentence), sentence).toBe(false)

    expect(offenders(zhTW)).toEqual([])
  })
})
