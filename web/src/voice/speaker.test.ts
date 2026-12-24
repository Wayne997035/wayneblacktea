import { afterEach, beforeEach, expect, test, vi } from 'vitest'
import { createSpeaker } from './speaker'

class FakeUtterance {
  lang = ''
  volume = 1
  voice: SpeechSynthesisVoice | null = null
  onend: (() => void) | null = null
  onerror: ((event: { error: string }) => void) | null = null
  readonly text: string
  constructor(text: string) {
    this.text = text
  }
}

function voice(name: string, lang: string, localService = true): SpeechSynthesisVoice {
  return { name, lang, localService, default: false, voiceURI: name }
}

class FakeSynth {
  voices: SpeechSynthesisVoice[] = [voice('tw', 'zh-TW')]
  uttered: FakeUtterance[] = []
  /** Fired from inside cancel(), the way some browsers do it. */
  onCancel: 'silent' | 'end' | 'error' = 'silent'
  private listeners = new Set<() => void>()

  getVoices = () => this.voices
  speak = vi.fn((utterance: FakeUtterance) => {
    this.uttered.push(utterance)
  })
  cancel = vi.fn(() => {
    const last: FakeUtterance | undefined = this.uttered[this.uttered.length - 1]
    if (this.onCancel === 'end') last?.onend?.()
    if (this.onCancel === 'error') last?.onerror?.({ error: 'canceled' })
  })
  addEventListener = (_type: 'voiceschanged', listener: () => void) => {
    this.listeners.add(listener)
  }
  removeEventListener = (_type: 'voiceschanged', listener: () => void) => {
    this.listeners.delete(listener)
  }
  loadVoices(voices: SpeechSynthesisVoice[]) {
    this.voices = voices
    this.listeners.forEach((listener) => listener())
  }
  texts() {
    return this.uttered.map((u) => u.text)
  }
  end(index: number) {
    this.uttered[index].onend?.()
  }
  fail(index: number, error: string) {
    this.uttered[index].onerror?.({ error })
  }
}

function setup() {
  const synth = new FakeSynth()
  const speaker = createSpeaker(synth as unknown as SpeechSynthesis)
  return { synth, speaker }
}

const THREE = '第一句。第二句。第三句。'
const THREE_SEGMENTS = ['第一句。', '第二句。', '第三句。']

beforeEach(() => {
  vi.useFakeTimers()
  vi.stubGlobal('SpeechSynthesisUtterance', FakeUtterance)
})

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

// [F1224-473] Stop means stop: nothing queued is ever sent.
test('stop clears queue', async () => {
  for (const onCancel of ['silent', 'end', 'error'] as const) {
    const { synth, speaker } = setup()
    synth.onCancel = onCancel
    const result = speaker.speak(THREE, 'zh-TW')
    speaker.stop()
    expect(synth.cancel).toHaveBeenCalled()
    synth.end(0)
    expect(synth.texts()).toEqual(['第一句。'])
    await expect(result).resolves.toBe('stopped')
  }
})

// [F1224-473] A stopped turn's events arriving afterwards change nothing.
test('late events ignored', async () => {
  const { synth, speaker } = setup()
  const first = speaker.speak(THREE, 'zh-TW')
  speaker.stop()
  const second = speaker.speak('甲。乙。', 'zh-TW')
  synth.end(0)
  synth.fail(0, 'synthesis-failed')
  synth.fail(0, 'canceled')
  expect(synth.texts()).toEqual(['第一句。', '甲。'])
  synth.end(1)
  synth.end(2)
  await expect(first).resolves.toBe('stopped')
  await expect(second).resolves.toBe('done')
  expect(synth.texts()).toEqual(['第一句。', '甲。', '乙。'])
})

// [F1224-473] One answer at a time.
test('new speak replaces old', async () => {
  for (const onCancel of ['silent', 'end', 'error'] as const) {
    const { synth, speaker } = setup()
    synth.onCancel = onCancel
    const first = speaker.speak(THREE, 'zh-TW')
    const second = speaker.speak('甲。乙。', 'zh-TW')
    expect(synth.cancel).toHaveBeenCalled()
    await expect(first).resolves.toBe('stopped')
    synth.end(0)
    expect(synth.texts()).toEqual(['第一句。', '甲。'])
    synth.end(1)
    synth.end(2)
    await expect(second).resolves.toBe('done')
  }
})

// [F1224-473] A turn still waiting for the voice list can be stopped too.
test('stop while waiting for voices', async () => {
  const { synth, speaker } = setup()
  synth.voices = []
  const stopped = speaker.speak(THREE, 'zh-TW')
  speaker.stop()
  synth.loadVoices([voice('tw', 'zh-TW')])
  vi.advanceTimersByTime(1000)
  expect(synth.speak).not.toHaveBeenCalled()
  await expect(stopped).resolves.toBe('stopped')

  synth.voices = []
  const replaced = speaker.speak('舊的。', 'zh-TW')
  const latest = speaker.speak('新的。', 'zh-TW')
  synth.loadVoices([voice('tw', 'zh-TW')])
  expect(synth.texts()).toEqual(['新的。'])
  synth.end(0)
  await expect(replaced).resolves.toBe('stopped')
  await expect(latest).resolves.toBe('done')
})

// [F1224-473] The unlock utterance goes out inside the user's gesture.
test('prime speaks synchronously', () => {
  const { synth, speaker } = setup()
  const listener = vi.fn()
  speaker.subscribe(listener)
  synth.voices = []
  speaker.prime()
  expect(synth.speak).toHaveBeenCalledTimes(1)
  expect(synth.uttered[0].volume).toBe(0)
  expect(synth.uttered[0].text.trim()).toBe('')
  expect(synth.cancel).not.toHaveBeenCalled()
  expect(listener).not.toHaveBeenCalled()
  expect(speaker.recentText()).toEqual([])

  void speaker.speak('等清單。', 'zh-TW')
  speaker.prime()
  expect(synth.speak).toHaveBeenCalledTimes(1)
  synth.loadVoices([voice('tw', 'zh-TW')])
  speaker.prime()
  expect(synth.speak).toHaveBeenCalledTimes(2)
  expect(synth.cancel).not.toHaveBeenCalled()

  expect(() => createSpeaker(undefined).prime()).not.toThrow()
})

// [F1224-473] Subscribers learn when sound starts and when it is over.
test('notifies start and end', () => {
  const { synth, speaker } = setup()
  const seen: boolean[] = []
  const unsubscribe = speaker.subscribe((speaking) => seen.push(speaking))

  void speaker.speak('一。二。', 'zh-TW')
  expect(seen).toEqual([true])
  synth.end(0)
  expect(seen).toEqual([true])
  synth.end(1)
  expect(seen).toEqual([true, false])

  void speaker.speak(THREE, 'zh-TW')
  speaker.stop()
  expect(seen).toEqual([true, false, true, false])

  void speaker.speak(THREE, 'zh-TW')
  synth.voices = []
  void speaker.speak('換一則。', 'zh-TW')
  expect(seen).toEqual([true, false, true, false, true, false])

  unsubscribe()
  synth.loadVoices([voice('tw', 'zh-TW')])
  expect(seen).toHaveLength(6)
})

// [F1224-473] A skipped segment is not a failure; no sound at all is.
test('all segments failed', async () => {
  const { synth, speaker } = setup()
  const failed = speaker.speak('一。二。', 'zh-TW')
  synth.fail(0, 'synthesis-failed')
  synth.fail(1, 'audio-busy')
  await expect(failed).resolves.toBe('failed')

  const partly = speaker.speak('三。四。', 'zh-TW')
  synth.fail(2, 'synthesis-failed')
  synth.end(3)
  await expect(partly).resolves.toBe('done')

  for (const error of ['canceled', 'interrupted']) {
    const before = synth.uttered.length
    const cut = speaker.speak('五。六。', 'zh-TW')
    synth.fail(before, error)
    await expect(cut).resolves.toBe('stopped')
    expect(synth.uttered).toHaveLength(before + 1)
  }
})

// [F1224-473] What is spoken is the cleaned text, never the markdown.
test('speaks cleaned segments', () => {
  const { synth, speaker } = setup()
  void speaker.speak('**重點**在這。看 [文件](https://example.com)。\nhttps://example.com/raw 之後重啟。', 'zh-TW')
  for (let i = 0; i < synth.uttered.length; i++) synth.end(i)
  expect(synth.uttered).toHaveLength(3)
  for (const text of synth.texts()) {
    expect(text).not.toMatch(/\*|\[|http/)
  }
  expect(speaker.recentText()).toEqual(synth.texts())
})

// [F1224-473] Nothing left after cleaning is not a failure.
test('nothing to say', async () => {
  const { synth, speaker } = setup()
  const listener = vi.fn()
  speaker.subscribe(listener)
  const result = speaker.speak('```\ncode\n```\nhttps://example.com', 'zh-TW')
  expect(synth.texts()).toEqual([])
  await expect(result).resolves.toBe('done')
  expect(listener).not.toHaveBeenCalled()
  expect(speaker.recentText()).toEqual([])
})

// [F1224-473] Chinese is never read by an English voice.
test('no matching voice', async () => {
  const { synth, speaker } = setup()
  synth.voices = [voice('us', 'en-US'), voice('cn', 'zh-CN'), voice('hk', 'zh-HK')]
  const listener = vi.fn()
  speaker.subscribe(listener)
  const result = speaker.speak(THREE, 'zh-TW')
  expect(synth.texts()).toEqual([])
  await expect(result).resolves.toBe('noVoice')
  expect(listener).not.toHaveBeenCalled()
  expect(speaker.recentText()).toEqual([])

  const silent = createSpeaker(undefined)
  await expect(silent.speak(THREE, 'zh-TW')).resolves.toBe('noVoice')
  expect(() => silent.stop()).not.toThrow()
})

// [F1224-473] An on-device voice keeps the answer off a remote synthesiser.
test('prefers local', () => {
  const cases = [
    { lang: 'zh-TW', voices: [voice('remote', 'zh-TW', false), voice('local', 'zh_TW')], want: 'local' },
    { lang: 'zh-TW', voices: [voice('us', 'en-US'), voice('cmn', 'cmn-TW')], want: 'cmn' },
    { lang: 'zh-TW', voices: [voice('hant', 'zh-hant-tw', false)], want: 'hant' },
    { lang: 'en-US', voices: [voice('gb', 'en-GB'), voice('remote', 'en-US', false), voice('local', 'en_us')], want: 'local' },
  ] as const
  for (const { lang, voices, want } of cases) {
    const { synth, speaker } = setup()
    synth.voices = [...voices]
    void speaker.speak('Hello.', lang)
    expect(synth.uttered[0].voice?.name).toBe(want)
    expect(synth.uttered[0].lang).toBe(lang)
  }
})

// [F1224-473] The voice list may arrive late, within one second.
test('waits for voices', async () => {
  const { synth, speaker } = setup()
  synth.voices = []
  const late = speaker.speak('晚到。', 'zh-TW')
  synth.loadVoices([])
  vi.advanceTimersByTime(999)
  expect(synth.speak).not.toHaveBeenCalled()
  synth.loadVoices([voice('tw', 'zh-TW')])
  expect(synth.texts()).toEqual(['晚到。'])
  vi.advanceTimersByTime(1)
  synth.loadVoices([voice('tw', 'zh-TW')])
  synth.end(0)
  await expect(late).resolves.toBe('done')
  expect(synth.speak).toHaveBeenCalledTimes(1)

  synth.voices = []
  let settled: string | undefined
  void speaker.speak('等不到。', 'zh-TW').then((result) => (settled = result))
  await vi.advanceTimersByTimeAsync(999)
  expect(settled).toBeUndefined()
  await vi.advanceTimersByTimeAsync(1)
  expect(settled).toBe('noVoice')
  synth.loadVoices([voice('tw', 'zh-TW')])
  expect(synth.speak).toHaveBeenCalledTimes(1)
})

// [F1224-474] What may still be coming back through the microphone.
test('recent text', () => {
  const { synth, speaker } = setup()
  void speaker.speak(THREE, 'zh-TW')
  expect(speaker.recentText()).toEqual(THREE_SEGMENTS)
  vi.advanceTimersByTime(60_000)
  expect(speaker.recentText()).toEqual(THREE_SEGMENTS)
  synth.end(0)
  synth.end(1)
  synth.end(2)
  const ended = Date.now()
  vi.advanceTimersByTime(2000)
  expect(speaker.recentText()).toEqual(THREE_SEGMENTS)
  vi.advanceTimersByTime(1)
  expect(speaker.recentText()).toEqual([])
  // A slow transcription still asks about the moment recording began.
  expect(speaker.recentText(ended + 2000)).toEqual(THREE_SEGMENTS)
  expect(speaker.recentText(ended + 2001)).toEqual([])

  vi.advanceTimersByTime(10_000)
  void speaker.speak(THREE, 'zh-TW')
  speaker.stop()
  vi.advanceTimersByTime(2000)
  expect(speaker.recentText()).toEqual(THREE_SEGMENTS)

  vi.advanceTimersByTime(10_000)
  void speaker.speak('舊一。舊二。', 'zh-TW')
  void speaker.speak('新的。', 'zh-TW')
  expect(speaker.recentText()).toEqual(['舊一。', '舊二。', '新的。'])

  vi.advanceTimersByTime(10_000)
  speaker.stop()
  vi.advanceTimersByTime(10_000)
  synth.voices = []
  void speaker.speak('沒出聲。', 'zh-TW')
  speaker.stop()
  expect(speaker.recentText()).toEqual([])
})
