// Text side of voice replies: what gets read aloud, and whether the microphone
// only heard it back. Pure functions; nothing here is logged.

const MAX_SEGMENT_CHARS = 200
const MIN_PARTIAL_ECHO_CHARS = 4

const FENCE_OPEN = /^[\s>]*(`{3,}(?=[^`]*$)|~{3,})/
const FENCE_CLOSE = /^[\s>]*(`{3,}|~{3,})\s*$/
const TABLE_DIVIDER = /^\s*\|?\s*:?-+:?\s*(\|\s*:?-*:?\s*)*\|?\s*$/
const RULE_LINE = /^\s*(([*_=])\s*)(\2\s*){2,}$/

// A sentence ends at full-width or "!?" punctuation, or at a half-width period
// followed by space, non-ASCII or nothing (so "3.5" and "speaker.ts" survive).
// Closing quotes and brackets stay with their sentence.
const SENTENCE_END = /(?:[。！？!?…]|\.(?![\x21-\x7E]))+[」』”’）】》]*/g
const COMMA_BREAK = /(?<=[，、]|,(?!\d))/

function dropCodeBlocks(markdown: string): string[] {
  const kept: string[] = []
  let fence = ''
  for (const line of markdown.split(/\r?\n/)) {
    if (fence) {
      const close = FENCE_CLOSE.exec(line)?.[1]
      if (close && close.startsWith(fence)) fence = ''
      continue
    }
    const open = FENCE_OPEN.exec(line)?.[1]
    if (open) fence = open
    else kept.push(line)
  }
  return kept
}

function cleanLine(line: string): string {
  if (TABLE_DIVIDER.test(line) || RULE_LINE.test(line)) return ''
  let text = line
    .replace(/^\s*(>\s*)+/, '')
    .replace(/^\s*#{1,6}\s+/, '')
    .replace(/^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\]\s+)?/, '')
    // Images first, so a linked image collapses to its alt text.
    .replace(/!\[([^\]]*)\]\((?:[^()]|\([^()]*\))*\)/g, '$1')
    .replace(/\[([^\]]*)\]\((?:[^()]|\([^()]*\))*\)/g, '$1')
    .replace(/<br\s*\/?>/gi, ' ')
    // "<5" and ">90" are comparisons, not tags.
    .replace(/<[A-Za-z/][^>\n]*>/g, '')
    .replace(/https?:\/\/[\x21-\x7E]*/gi, '')
  if (text.includes('|')) {
    text = text.replace(/^\s*\||\|\s*$/g, '').replace(/\s*\|+\s*/g, ', ')
  }
  return (
    text
      .replace(/\*\*(?=\S)(.+?)(?<=\S)\*\*/g, '$1')
      .replace(/~~(?=\S)(.+?)(?<=\S)~~/g, '$1')
      .replace(/(?<![A-Za-z0-9])\*(?=\S)([^*]+?)(?<=\S)\*(?![A-Za-z0-9])/g, '$1')
      // Underscores inside identifiers (GROQ_API_KEY) are not emphasis.
      .replace(/(?<![A-Za-z0-9_])(__?)(?=[^\s_])(.+?)(?<=[^\s_])\1(?![A-Za-z0-9_])/g, '$2')
      .replace(/`/g, '')
  )
}

function splitSentences(line: string): string[] {
  const sentences: string[] = []
  let start = 0
  for (const match of line.matchAll(SENTENCE_END)) {
    const end = match.index + match[0].length
    sentences.push(line.slice(start, end))
    start = end
  }
  sentences.push(line.slice(start))
  return sentences
}

/** Cuts an over-long sentence at commas, and by length when that is not enough. */
function limitLength(sentence: string): string[] {
  if (Array.from(sentence).length <= MAX_SEGMENT_CHARS) return [sentence]
  const parts: string[] = []
  let pending: string[] = []
  for (const clause of sentence.split(COMMA_BREAK)) {
    const chars = Array.from(clause)
    if (pending.length + chars.length > MAX_SEGMENT_CHARS && pending.length > 0) {
      parts.push(pending.join(''))
      pending = []
    }
    pending = pending.concat(chars)
    while (pending.length > MAX_SEGMENT_CHARS) {
      parts.push(pending.slice(0, MAX_SEGMENT_CHARS).join(''))
      pending = pending.slice(MAX_SEGMENT_CHARS)
    }
  }
  parts.push(pending.join(''))
  return parts
}

/** [F1224-472] The segments of a markdown answer, in the order they are read. */
export function toSpeechSegments(markdown: string): string[] {
  return dropCodeBlocks(markdown)
    .flatMap((line) => splitSentences(cleanLine(line).replace(/\s+/g, ' ').trim()))
    .flatMap((sentence) => limitLength(sentence.trim()))
    .map((segment) => segment.trim())
    .filter((segment) => /[\p{L}\p{N}]/u.test(segment))
}

function normalize(text: string): string {
  return text.toLowerCase().replace(/[^\p{L}\p{M}\p{N}]/gu, '')
}

/** [F1224-474] True when the transcript is our own voice picked up again. */
export function isEcho(transcript: string, spoken: string[]): boolean {
  const heard = normalize(transcript)
  if (!heard) return false
  const said = spoken.map(normalize)
  // A short "好" from the user must not vanish because an answer contains it.
  if (Array.from(heard).length < MIN_PARTIAL_ECHO_CHARS) return said.includes(heard)
  return said.join('').includes(heard)
}
