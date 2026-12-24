import { expect, test } from 'vitest'
import { isEcho, toSpeechSegments } from './speechText'

// [F1224-472] Markdown becomes plain, speakable segments.
test('segments', () => {
  const answer = '今天完成了 **兩件事**。\n\n- 看 [文件](https://example.com/doc)\n- 詳情在 https://example.com/x 。'
  expect(toSpeechSegments(answer)).toEqual(['今天完成了 兩件事。', '看 文件', '詳情在 。'])

  expect(toSpeechSegments('# 標題\n## *斜體* 與 _另一個_ 與 __粗__\n> > 引言\n1. 第一\n2) 第二\n* 第三\n+ 第四')).toEqual([
    '標題',
    '斜體 與 另一個 與 粗',
    '引言',
    '第一',
    '第二',
    '第三',
    '第四',
  ])
  expect(toSpeechSegments('***很重要*** 而且 ~~作廢~~')).toEqual(['很重要 而且 作廢'])
  expect(toSpeechSegments('設定 `GROQ_API_KEY` 與 MAX_RUN_COUNT 就好')).toEqual(['設定 GROQ_API_KEY 與 MAX_RUN_COUNT 就好'])
  expect(toSpeechSegments('算式 2*3*4 不變')).toEqual(['算式 2*3*4 不變'])
  expect(toSpeechSegments('<b>注意</b><br/>![架構圖](https://example.com/a_(1).png)')).toEqual(['注意 架構圖'])

  expect(toSpeechSegments('| 名稱 | 狀態 |\n|---|:--:|\n| 部署 | 完成 |\n\n---\n***')).toEqual(['名稱, 狀態', '部署, 完成'])

  expect(toSpeechSegments('先看。\n```ts\nconst a = 1\n```\n再看。\n~~~\nx\n~~~')).toEqual(['先看。', '再看。'])
  expect(toSpeechSegments('前面。\n```\n沒有收尾')).toEqual(['前面。'])
  expect(toSpeechSegments('````\n```\n內層\n```\n````\n外面')).toEqual(['外面'])

  // A bare address stops at whitespace or at the first non-ASCII character.
  expect(toSpeechSegments('網址 https://example.com/a,然後重啟服務。')).toEqual(['網址 然後重啟服務。'])
  expect(toSpeechSegments('網址 http://example.com/a，然後重啟服務。')).toEqual(['網址 ，然後重啟服務。'])

  // A half-width period ends a sentence only before space, non-ASCII or the end.
  expect(toSpeechSegments('版本 3.5 改了 speaker.ts。')).toEqual(['版本 3.5 改了 speaker.ts。'])
  expect(toSpeechSegments('Done. Next one! Why? 好.然後？對！')).toEqual(['Done.', 'Next one!', 'Why?', '好.', '然後？', '對！'])
  expect(toSpeechSegments('他說「好。」然後走了')).toEqual(['他說「好。」', '然後走了'])

  // Only "<" followed by a letter or "/" opens a tag.
  expect(toSpeechSegments('延遲 <5 秒,成功率 >90%。')).toEqual(['延遲 <5 秒,成功率 >90%。'])

  expect(toSpeechSegments('')).toEqual([])
  expect(toSpeechSegments('...\n```\ncode\n```\nhttps://example.com')).toEqual([])

  // Over 200 characters: cut at commas first, then hard.
  const clause = `${'字'.repeat(120)}，`
  expect(toSpeechSegments(`${clause}${clause}`)).toEqual([clause, clause])
  expect(toSpeechSegments('字'.repeat(450)).map((s) => s.length)).toEqual([200, 200, 50])
  expect(toSpeechSegments('字'.repeat(200))).toHaveLength(1)
})

// [F1224-474] A transcript of our own voice is recognised.
test('echo', () => {
  const spoken = ['今天完成了兩件事。', 'Deploy is done!']
  expect(isEcho('今天完成了兩件事', spoken)).toBe(true)
  expect(isEcho('兩件事，deploy IS', spoken)).toBe(true)
  expect(isEcho('今天 完成了, 兩件事?', spoken)).toBe(true)
  expect(isEcho('幫我建一個任務', spoken)).toBe(false)

  // Short replies count only when they are a whole segment.
  expect(isEcho('好', ['好的，我來處理。'])).toBe(false)
  expect(isEcho('兩件事', spoken)).toBe(false)
  expect(isEcho('好。', ['好', '下一步'])).toBe(true)

  expect(isEcho('，。', spoken)).toBe(false)
  expect(isEcho('今天完成了', [])).toBe(false)
})
