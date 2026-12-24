import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import { fetchVoiceEnabled, transcribe } from './api'
import { useVoiceCapture, type UseVoiceCaptureOptions, type VoiceBrowser } from './useVoiceCapture'

vi.mock('./api', () => ({ fetchVoiceEnabled: vi.fn(), transcribe: vi.fn() }))

class FakeTrack extends EventTarget {
  readyState: MediaStreamTrackState = 'live'
  muted = false
  stop = vi.fn(() => {
    this.readyState = 'ended'
  })
}

function fakeStream() {
  const track = new FakeTrack()
  const stream = { getTracks: () => [track], getAudioTracks: () => [track] }
  return { track, stream: stream as unknown as MediaStream }
}

/** What the microphone hears right now. */
let level = 0

/** Number (from 1) of the recorder whose constructor or start() throws. */
let failConstruct = 0
let failStart = 0
let constructed = 0
let supported: string[] = []
const recorders: FakeRecorder[] = []

/**
 * Stops like the real one: inactive at once, then `dataavailable` and `stop`.
 * The blob is as many bytes long as the recorder's number, which tells the
 * uploads apart.
 */
class FakeRecorder {
  static isTypeSupported = (type: string) => supported.includes(type)
  state: RecordingState = 'inactive'
  ondataavailable: ((event: { data: Blob }) => void) | null = null
  onstop: (() => void) | null = null
  onerror: (() => void) | null = null
  readonly id: number
  readonly options: MediaRecorderOptions

  constructor(_stream: MediaStream, options: MediaRecorderOptions) {
    this.id = ++constructed
    this.options = options
    if (this.id === failConstruct) throw new Error('no recorder')
    recorders.push(this)
  }

  get mimeType() {
    return this.options.mimeType ?? 'audio/webm'
  }

  start() {
    if (this.id === failStart) throw new Error('cannot start')
    this.state = 'recording'
  }

  stop() {
    if (this.state === 'inactive') return
    this.state = 'inactive'
    queueMicrotask(() => {
      this.ondataavailable?.({ data: new Blob(['x'.repeat(this.id)], { type: this.mimeType }) })
      this.onstop?.()
    })
  }
}

let failContext = false
const contexts: FakeAudioContext[] = []

class FakeAudioContext {
  // Never settles, as in a browser that has not allowed audio yet.
  resume = vi.fn(() => new Promise<void>(() => {}))
  close = vi.fn(() => Promise.resolve())
  constructor() {
    if (failContext) throw new Error('no audio')
    contexts.push(this)
  }
  createMediaStreamSource() {
    return { connect: () => {} }
  }
  createAnalyser() {
    return { fftSize: 2048, getFloatTimeDomainData: (samples: Float32Array) => samples.fill(level) }
  }
}

let visibility: DocumentVisibilityState = 'visible'
const hide = () =>
  act(() => {
    visibility = 'hidden'
    document.dispatchEvent(new Event('visibilitychange'))
  })

const tick = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
const speak = async (ms: number) => {
  level = 0.5
  await tick(ms)
}
const quiet = async (ms: number) => {
  level = 0
  await tick(ms)
}
/** One segment: a second of voice, then enough silence to end it. */
const segment = async () => {
  await speak(1000)
  await quiet(1600)
}

/** Every transcription stays pending until the test settles it. */
function holdTranscriptions() {
  const pending: { resolve: (text: string) => void; reject: (err: Error) => void }[] = []
  vi.mocked(transcribe).mockImplementation(
    () => new Promise<string>((resolve, reject) => pending.push({ resolve, reject })),
  )
  return pending
}

/** Sizes of the uploaded blobs, i.e. the recorders they came from. */
const uploads = () => vi.mocked(transcribe).mock.calls.map(([blob]) => blob.size)

interface SetupOptions {
  browser?: (complete: VoiceBrowser) => VoiceBrowser
  options?: Partial<UseVoiceCaptureOptions>
  strict?: boolean
}

async function setup({ browser: shape, options, strict }: SetupOptions = {}) {
  const streams: ReturnType<typeof fakeStream>[] = []
  const getUserMedia = vi.fn((constraints?: MediaStreamConstraints) => {
    void constraints
    const next = fakeStream()
    streams.push(next)
    return Promise.resolve(next.stream)
  })
  const complete = {
    mediaDevices: { getUserMedia },
    MediaRecorder: FakeRecorder,
    AudioContext: FakeAudioContext,
  } as unknown as VoiceBrowser
  const onText = vi.fn<(text: string, startedAt: number) => void>()
  const onSpeechStart = vi.fn<() => void>()
  const props: UseVoiceCaptureOptions = {
    lang: 'zh',
    channelOpen: true,
    onText,
    onSpeechStart,
    browser: shape ? shape(complete) : complete,
    ...options,
  }
  const hook = renderHook((p: UseVoiceCaptureOptions) => useVoiceCapture(p), {
    initialProps: props,
    reactStrictMode: strict,
  })
  await tick()
  const rerender = (patch: Partial<UseVoiceCaptureOptions>) => {
    Object.assign(props, patch)
    hook.rerender({ ...props })
  }
  const start = async () => {
    act(() => hook.result.current.start())
    await tick()
  }
  const stop = () => act(() => hook.result.current.stop())
  return { ...hook, rerender, start, stop, getUserMedia, streams, onText, onSpeechStart }
}

/** getUserMedia calls that are answered when the test says so. */
function holdPermission(getUserMedia: Awaited<ReturnType<typeof setup>>['getUserMedia']) {
  const asked: (ReturnType<typeof fakeStream> & { allow: () => void; deny: (name: string) => void })[] = []
  getUserMedia.mockImplementation(
    () =>
      new Promise<MediaStream>((resolve, reject) => {
        const next = fakeStream()
        asked.push({
          ...next,
          allow: () => resolve(next.stream),
          deny: (name) => reject(new DOMException('denied', name)),
        })
      }),
  )
  return asked
}

beforeEach(() => {
  vi.useFakeTimers()
  level = 0
  failConstruct = 0
  failStart = 0
  failContext = false
  constructed = 0
  supported = ['audio/webm;codecs=opus', 'audio/mp4', 'audio/ogg;codecs=opus']
  recorders.length = 0
  contexts.length = 0
  visibility = 'visible'
  Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => visibility })
  vi.mocked(fetchVoiceEnabled).mockReset().mockResolvedValue(true)
  vi.mocked(transcribe).mockReset().mockResolvedValue('今天進度')
})

afterEach(() => {
  Reflect.deleteProperty(document, 'visibilityState')
  vi.useRealTimers()
})

describe('useVoiceCapture', () => {
  // [F1224-466]
  it('hidden when unavailable', async () => {
    const cases: { enabled: boolean; browser: (b: VoiceBrowser) => VoiceBrowser }[] = [
      { enabled: false, browser: (b) => b },
      { enabled: true, browser: (b) => ({ ...b, MediaRecorder: undefined }) },
      { enabled: true, browser: (b) => ({ ...b, mediaDevices: undefined }) },
    ]
    for (const { enabled, browser } of cases) {
      vi.mocked(fetchVoiceEnabled).mockResolvedValue(enabled)
      const voice = await setup({ browser })
      await voice.start()
      expect(voice.result.current).toMatchObject({
        available: false,
        listening: false,
        track: null,
        error: null,
      })
      expect(voice.getUserMedia).not.toHaveBeenCalled()
      voice.unmount()
    }

    vi.mocked(fetchVoiceEnabled).mockResolvedValue(true)
    const voice = await setup()
    expect(voice.result.current.available).toBe(true)
    expect(voice.getUserMedia).not.toHaveBeenCalled()
  })

  // [F1224-466] jsdom has none of the browser APIs: the defaults mean unavailable
  it('is unavailable in a browser without the media APIs', async () => {
    const voice = await setup({ options: { browser: undefined } })
    expect(voice.result.current.available).toBe(false)
  })

  // [F1224-470]
  it('asks for echo cancellation and records at 32 kbit/s in the first supported type', async () => {
    for (const types of [
      ['audio/webm;codecs=opus', 'audio/mp4'],
      ['audio/mp4', 'audio/ogg;codecs=opus'],
      ['audio/ogg;codecs=opus'],
    ]) {
      supported = types
      recorders.length = 0
      const voice = await setup()
      await voice.start()
      expect(voice.getUserMedia).toHaveBeenCalledWith({
        audio: { echoCancellation: true, noiseSuppression: true },
      })
      expect(recorders[0].options).toEqual({ mimeType: types[0], audioBitsPerSecond: 32_000 })
      expect(voice.result.current.listening).toBe(true)
      expect(voice.result.current.track).toBe(voice.streams[0].track)
      expect(contexts[contexts.length - 1].resume).toHaveBeenCalled()
      voice.unmount()
    }
  })

  // [F1224-470]
  it.each(['NotAllowedError', 'SecurityError'])('permission denied: %s', async (refusal) => {
    const voice = await setup()
    const asked = holdPermission(voice.getUserMedia)

    await voice.start()
    expect(voice.result.current.listening).toBe(true)
    await act(async () => asked[0].deny(refusal))
    expect(voice.result.current).toMatchObject({
      listening: false,
      track: null,
      error: 'permissionDenied',
    })

    await voice.start()
    expect(voice.getUserMedia).toHaveBeenCalledTimes(2)
    expect(voice.result.current.error).toBeNull()
    await act(async () => asked[1].deny('NotFoundError'))
    expect(voice.result.current).toMatchObject({ listening: false, error: 'failed' })

    await voice.start()
    await act(async () => asked[2].allow())
    expect(voice.result.current.track).toBe(asked[2].track)

    // a late refusal of a cancelled request changes nothing
    voice.stop()
    await voice.start()
    voice.stop()
    await act(async () => asked[3].deny('NotAllowedError'))
    expect(voice.result.current.error).toBeNull()
  })

  // [F1224-470] the app runs in StrictMode, which mounts everything twice
  it.each([false, true])('start is single and cancellable (strict mode: %s)', async (strict) => {
    const voice = await setup({ strict })
    const asked = holdPermission(voice.getUserMedia)

    await voice.start()
    await voice.start()
    expect(asked).toHaveLength(1)

    voice.stop()
    expect(voice.result.current.listening).toBe(false)
    await voice.start()
    expect(asked).toHaveLength(2)
    await act(async () => {
      asked[0].allow()
      asked[1].allow()
    })
    expect(asked[0].track.stop).toHaveBeenCalled()
    expect(asked[1].track.stop).not.toHaveBeenCalled()
    expect(voice.result.current.track).toBe(asked[1].track)
    expect(recorders).toHaveLength(1)
    voice.stop()
    expect(asked.map((a) => a.track.readyState)).toEqual(['ended', 'ended'])
    expect(voice.result.current.track).toBeNull()
  })

  // [F1224-470] the permission prompt outlives the reason to listen
  it.each(['hidden', 'channel closed', 'unmounted'])(
    'start is single and cancellable: %s while asking',
    async (reason) => {
      const voice = await setup()
      const asked = holdPermission(voice.getUserMedia)
      await voice.start()

      if (reason === 'hidden') hide()
      else if (reason === 'channel closed') act(() => voice.rerender({ channelOpen: false }))
      else voice.unmount()

      await act(async () => asked[0].allow())
      expect(asked[0].track.stop).toHaveBeenCalled()
      expect(recorders).toHaveLength(0)
      if (reason !== 'unmounted') {
        expect(voice.result.current).toMatchObject({ listening: false, track: null })
      }
    },
  )

  // [F1224-470]
  it('does not ask while the tab is hidden or the channel is closed', async () => {
    const voice = await setup({ options: { channelOpen: false } })
    await voice.start()
    act(() => voice.rerender({ channelOpen: true }))
    visibility = 'hidden'
    await voice.start()
    expect(voice.getUserMedia).not.toHaveBeenCalled()
    expect(voice.result.current.listening).toBe(false)
  })

  // [F1224-469]
  it.each(['stop', 'hidden', 'channel closed', 'unmounted', 'track ended'])(
    'auto stop: %s',
    async (reason) => {
      const voice = await setup()
      await voice.start()
      await speak(1000)
      const { track } = voice.streams[0]

      if (reason === 'stop') voice.stop()
      else if (reason === 'hidden') hide()
      else if (reason === 'channel closed') act(() => voice.rerender({ channelOpen: false }))
      else if (reason === 'unmounted') voice.unmount()
      else
        act(() => {
          track.readyState = 'ended'
          track.dispatchEvent(new Event('ended'))
        })
      await tick()

      expect(track.stop).toHaveBeenCalled()
      expect(recorders.map((r) => r.state)).toEqual(['inactive'])
      expect(contexts[0].close).toHaveBeenCalled()
      if (reason !== 'unmounted') {
        expect(voice.result.current).toMatchObject({ listening: false, track: null, error: null })
      }
      await quiet(10_000)
      expect(recorders).toHaveLength(1)
      expect(transcribe).not.toHaveBeenCalled()
      expect(vi.getTimerCount()).toBe(0)
    },
  )

  // [F1224-469]
  it('auto stop: two minutes without speech', async () => {
    const voice = await setup()
    await voice.start()
    const { track } = voice.streams[0]
    await quiet(119_900)
    expect(track.stop).not.toHaveBeenCalled()
    await quiet(200)
    expect(track.stop).toHaveBeenCalled()
    expect(voice.result.current).toMatchObject({ listening: false, track: null })
    expect(transcribe).not.toHaveBeenCalled()
  })

  // [F1224-469] counted from the last start or end of a segment
  it('auto stop: speech restarts the two minutes', async () => {
    const voice = await setup()
    await voice.start()
    await quiet(100_000)
    await segment() // ends at about 102.5 s
    const { track } = voice.streams[0]
    await quiet(119_000)
    expect(track.stop).not.toHaveBeenCalled()
    await quiet(2000)
    expect(track.stop).toHaveBeenCalled()
  })

  // [F1224-469] the segment the recorder hands over while stopping is not sent
  it('auto stop: nothing is sent once stopped', async () => {
    const voice = await setup()
    await voice.start()
    await speak(1000)
    level = 0
    act(() => {
      vi.advanceTimersByTime(1600) // the segment ends; its data is still on the way
      voice.result.current.stop()
    })
    expect(recorders[0].onstop).not.toBeNull()
    await tick()
    expect(transcribe).not.toHaveBeenCalled()
  })

  // [F1224-468] the recorder is open before the first word is spoken
  it('uploads the recorder that was open before the voice started', async () => {
    const voice = await setup()
    await voice.start()
    await quiet(4900)
    await segment()
    expect(uploads()).toEqual([1])
    expect(transcribe).toHaveBeenCalledWith(expect.anything(), 'zh')
    expect(vi.mocked(transcribe).mock.calls[0][0].type).toBe('audio/webm;codecs=opus')
    expect(voice.onText).toHaveBeenCalledWith('今天進度', expect.any(Number))
    expect(recorders).toHaveLength(2)
  })

  // [F1224-468]
  it('keeps the recorder through a pause in a segment', async () => {
    const voice = await setup()
    await voice.start()
    await quiet(3500)
    await speak(1000)
    await quiet(1000) // crosses the 5 s mark
    await speak(1000)
    expect(recorders).toHaveLength(1)
    await quiet(1600)
    expect(uploads()).toEqual([1])
  })

  // [F1224-468]
  it('reopens the recorder during long silence without uploading', async () => {
    const voice = await setup()
    await voice.start()
    await quiet(12_000)
    expect(recorders.map((r) => r.state)).toEqual(['inactive', 'inactive', 'recording'])
    expect(transcribe).not.toHaveBeenCalled()
  })

  // [F1224-468]
  it('takes a raised threshold without reopening the microphone', async () => {
    const voice = await setup()
    await voice.start()
    await segment()
    expect(voice.onSpeechStart).toHaveBeenCalledTimes(1)

    act(() => voice.rerender({ threshold: 0.8 }))
    await segment()
    expect(voice.onSpeechStart).toHaveBeenCalledTimes(1)
    expect(transcribe).toHaveBeenCalledTimes(1)
    expect(voice.getUserMedia).toHaveBeenCalledTimes(1)

    act(() => voice.rerender({ threshold: undefined }))
    await segment()
    expect(voice.onSpeechStart).toHaveBeenCalledTimes(2)
  })

  // [F1224-471]
  it('calls the callbacks and language of the latest render', async () => {
    const voice = await setup()
    await voice.start()
    const onText = vi.fn()
    const onSpeechStart = vi.fn()
    act(() => voice.rerender({ onText, onSpeechStart, lang: 'en' }))
    await segment()
    expect(onSpeechStart).toHaveBeenCalledTimes(1)
    expect(onText).toHaveBeenCalledWith('今天進度', expect.any(Number))
    expect(transcribe).toHaveBeenCalledWith(expect.anything(), 'en')
    expect(voice.onText).not.toHaveBeenCalled()
    expect(voice.onSpeechStart).not.toHaveBeenCalled()
  })

  // [F1224-471]
  it('one transcription at a time', async () => {
    const pending = holdTranscriptions()
    const voice = await setup()
    await voice.start()
    await segment()
    await segment()
    await segment()
    expect(uploads()).toEqual([1])

    // only the newest waiting segment is kept
    await act(async () => pending[0].resolve('一'))
    expect(uploads()).toEqual([1, 3])
    await act(async () => pending[1].resolve(''))
    expect(voice.onText.mock.calls).toEqual([['一', expect.any(Number)]])

    // one in flight and one waiting when it stops
    await segment()
    await segment()
    voice.stop()
    await act(async () => pending[2].resolve('二'))
    expect(transcribe).toHaveBeenCalledTimes(3)
    expect(voice.onText.mock.calls).toEqual([['一', expect.any(Number)]])
  })

  // [F1224-471]
  it('restart is not blocked', async () => {
    holdTranscriptions()
    const voice = await setup()
    await voice.start()
    await segment()
    voice.stop()
    await voice.start()
    await segment()
    expect(transcribe).toHaveBeenCalledTimes(2)
  })

  // [F1224-471]
  it('a late reply of the previous round keeps the new round busy', async () => {
    const pending = holdTranscriptions()
    const voice = await setup()
    await voice.start()
    await segment()
    voice.stop()
    await voice.start()
    await segment()

    await act(async () => pending[0].resolve('舊的'))
    expect(voice.onText).not.toHaveBeenCalled()
    await segment()
    expect(transcribe).toHaveBeenCalledTimes(2)

    await act(async () => pending[1].resolve('新的'))
    expect(transcribe).toHaveBeenCalledTimes(3)
    expect(voice.onText.mock.calls).toEqual([['新的', expect.any(Number)]])
  })

  // [F1224-517]
  it('tells when the segment began', async () => {
    const pending = holdTranscriptions()
    const voice = await setup()
    const began: number[] = []
    voice.onSpeechStart.mockImplementation(() => began.push(Date.now()))
    await voice.start()
    await segment()
    await segment() // starts while the first one still waits for its reply
    expect(began).toHaveLength(2)

    await act(async () => pending[0].resolve('一'))
    expect(voice.onText).toHaveBeenLastCalledWith('一', began[0])
    await act(async () => pending[1].resolve('二'))
    expect(voice.onText).toHaveBeenLastCalledWith('二', began[1])
  })

  // [F1224-519]
  it('reports speech until every segment is settled', async () => {
    const pending = holdTranscriptions()
    const voice = await setup()
    const hearing = () => voice.result.current.hearing
    await voice.start()
    expect(hearing()).toBe(false)

    await speak(1000)
    expect(hearing()).toBe(true) // not ended yet
    await quiet(1600)
    await act(async () => pending[0].resolve(''))
    expect(hearing()).toBe(false)

    // the first reply arrives while the second one is being said
    await segment()
    await speak(1000)
    await act(async () => pending[1].resolve('一'))
    expect(hearing()).toBe(true)
    await quiet(1600)
    await act(async () => pending[2].resolve('二'))
    expect(hearing()).toBe(false)

    // a third segment pushes the queued second one out
    await segment()
    await segment()
    await segment()
    await act(async () => pending[3].resolve('三'))
    expect(hearing()).toBe(true)
    await act(async () => pending[4].resolve('五'))
    expect(hearing()).toBe(false)

    await segment()
    await act(async () => pending[5].reject(new Error('502')))
    expect(hearing()).toBe(false)

    // stopping ends it at once; the old reply does not touch the new round
    await segment()
    expect(hearing()).toBe(true)
    voice.stop()
    expect(hearing()).toBe(false)
    await voice.start()
    await speak(1000)
    await act(async () => pending[6].resolve('舊的'))
    expect(hearing()).toBe(true)
  })

  // [F1224-471]
  it('transcription failure keeps listening', async () => {
    const pending = holdTranscriptions()
    const voice = await setup()
    await voice.start()
    await segment()
    await segment()

    await act(async () => pending[0].reject(new Error('502')))
    const { track } = voice.streams[0]
    expect(track.stop).not.toHaveBeenCalled()
    expect(voice.result.current).toMatchObject({ listening: true, track, error: 'failed' })
    expect(transcribe).toHaveBeenCalledTimes(2) // the waiting segment still goes out

    await act(async () => pending[1].resolve('好'))
    expect(voice.result.current.error).toBeNull()

    // cleared by the next start as well
    await segment()
    await act(async () => pending[2].reject(new Error('429')))
    voice.stop()
    expect(voice.result.current.error).toBe('failed')
    await voice.start()
    expect(voice.result.current.error).toBeNull()

    // a failure that arrives after the stop says nothing
    await segment()
    voice.stop()
    await act(async () => pending[3].reject(new Error('late')))
    expect(voice.result.current.error).toBeNull()
  })

  // [F1224-469] a failure after the microphone is open must not leave it open
  it.each([
    ['the audio context', () => (failContext = true), 0],
    ['the first recorder', () => (failConstruct = 1), 0],
    ['starting the first recorder', () => (failStart = 1), 0],
    ['reopening a silent recorder', () => (failConstruct = 2), 6000],
    ['starting a reopened recorder', () => (failStart = 2), 6000],
  ])('stops everything when %s throws', async (_name, breakIt, after) => {
    breakIt()
    const voice = await setup()
    await voice.start()
    await quiet(after)
    expect(voice.streams[0].track.stop).toHaveBeenCalled()
    expect(voice.result.current).toMatchObject({ listening: false, track: null, error: 'failed' })
    expect(vi.getTimerCount()).toBe(0)
  })

  // [F1224-469] a broken recorder must not leave the lamp on while words are lost
  it('stops everything when the recorder fails', async () => {
    const voice = await setup()
    await voice.start()
    await speak(1000)
    act(() => recorders[0].onerror?.())
    await quiet(1600)
    expect(voice.streams[0].track.stop).toHaveBeenCalled()
    expect(voice.result.current).toMatchObject({ listening: false, track: null, error: 'failed' })
    expect(transcribe).not.toHaveBeenCalled()

    // a late error from a recorder of that round leaves the next round alone
    await voice.start()
    act(() => recorders[0].onerror?.())
    expect(voice.streams[1].track.stop).not.toHaveBeenCalled()
    expect(voice.result.current).toMatchObject({ listening: true, error: null })
  })

  // [F1224-469]
  it('stops everything when opening the next segment throws', async () => {
    failConstruct = 2
    const voice = await setup()
    await voice.start()
    await segment()
    expect(voice.streams[0].track.stop).toHaveBeenCalled()
    expect(voice.result.current).toMatchObject({ listening: false, track: null, error: 'failed' })
    expect(transcribe).not.toHaveBeenCalled()
  })
})
