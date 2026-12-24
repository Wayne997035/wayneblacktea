import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { fetchVoiceEnabled, transcribe, type VoiceLang } from './api'
import { createEndpointer, DEFAULT_THRESHOLD } from './endpoint'

const SAMPLE_MS = 50
/** [F1224-469] Listening ends after this long without speech. */
const NO_SPEECH_MS = 120_000
/** A recorder holding only silence is replaced at this age, so long silence is not uploaded. */
const SILENT_RECORDER_MAX_MS = 5000
const AUDIO_BITS_PER_SECOND = 32_000
const RECORDING_TYPES = ['audio/webm;codecs=opus', 'audio/mp4', 'audio/ogg;codecs=opus']

export type VoiceError = 'permissionDenied' | 'failed'

/** The browser APIs capture needs; replaceable in tests. */
export interface VoiceBrowser {
  mediaDevices?: Pick<MediaDevices, 'getUserMedia'>
  MediaRecorder?: {
    new (stream: MediaStream, options?: MediaRecorderOptions): MediaRecorder
    isTypeSupported: (type: string) => boolean
  }
  AudioContext?: new () => AudioContext
}

export interface UseVoiceCaptureOptions {
  lang: VoiceLang
  channelOpen: boolean
  /** Only called with non-empty text; `startedAt` is when its speech began (epoch ms). */
  onText: (text: string, startedAt: number) => void
  onSpeechStart: () => void
  /** Loudness that counts as voice; takes effect on the next reading. */
  threshold?: number
  browser?: VoiceBrowser
}

export interface VoiceCapture {
  available: boolean
  listening: boolean
  track: MediaStreamTrack | null
  error: VoiceError | null
  /** [F1224-519] Some segment has started and has no result yet. */
  hearing: boolean
  start: () => void
  stop: () => void
}

const defaultBrowser = (): VoiceBrowser => ({
  mediaDevices: navigator.mediaDevices,
  MediaRecorder: window.MediaRecorder,
  AudioContext: window.AudioContext,
})

const stopTracks = (stream: MediaStream) => stream.getTracks().forEach((track) => track.stop())

const isDenied = (err: unknown) =>
  typeof err === 'object' &&
  err !== null &&
  'name' in err &&
  (err.name === 'NotAllowedError' || err.name === 'SecurityError')

interface RoundEvents {
  latest: () => UseVoiceCaptureOptions
  setError: (error: VoiceError | null) => void
  setHearing: (hearing: boolean) => void
  /** The round has to end: its track ended, or nobody spoke. */
  stop: () => void
  fail: () => void
}

interface Segment {
  blob: Blob
  startedAt: number
}

/**
 * One round of listening on an open stream: cuts it into segments and has them
 * transcribed. Returns the release function; after it nothing is sent and no
 * reply is delivered. Releases by itself before throwing.
 */
function listen(stream: MediaStream, browser: VoiceBrowser, events: RoundEvents): () => void {
  let over = false
  let context: AudioContext | null = null
  let timer: ReturnType<typeof setInterval> | undefined
  let current: { recorder: MediaRecorder; chunks: Blob[]; openedAt: number } | null = null
  // [F1224-471] per round, so that an old request can neither block nor unblock a new one
  let busy = false
  let waiting: Segment | null = null
  /** [F1224-517] Date.now(), the clock the speaker uses; not performance.now(). */
  let segmentStartedAt = 0
  // [F1224-519] segments that have started and have no result yet
  let unsettled = 0
  const count = (change: number) => {
    unsettled += change
    events.setHearing(unsettled > 0)
  }

  // [F1224-469]
  const release = () => {
    over = true
    clearInterval(timer)
    stream.getTracks().forEach((track) => track.removeEventListener('ended', events.stop))
    stopTracks(stream)
    current?.recorder.stop()
    void context?.close().catch(() => {})
  }

  // [F1224-471] one request at a time; only the newest segment waits
  const send = (segment: Segment) => {
    if (over) return
    if (busy) {
      if (waiting) count(-1) // pushed out by a newer one
      waiting = segment
      return
    }
    busy = true
    void transcribe(segment.blob, events.latest().lang)
      .then(
        (text) => {
          if (over) return
          events.setError(null)
          if (text !== '') events.latest().onText(text, segment.startedAt)
        },
        () => {
          if (!over) events.setError('failed')
        },
      )
      .finally(() => {
        if (!over) count(-1)
        busy = false
        const next = waiting
        waiting = null
        if (next) send(next)
      })
  }

  try {
    const { MediaRecorder: Recorder, AudioContext: Context } = browser
    const [track] = stream.getAudioTracks()
    if (!Recorder || !Context || !track) throw new Error('voice capture is not possible')
    track.addEventListener('ended', events.stop)

    context = new Context()
    // Not awaited: where audio is not allowed yet the promise may never settle.
    void context.resume().catch(() => {})
    const analyser = context.createAnalyser()
    context.createMediaStreamSource(stream).connect(analyser)
    const samples = new Float32Array(analyser.fftSize)

    const mimeType = RECORDING_TYPES.find((type) => Recorder.isTypeSupported(type))
    // [F1224-468] a recorder per segment: each upload needs its own file header
    const open = () => {
      const recorder = new Recorder(stream, { mimeType, audioBitsPerSecond: AUDIO_BITS_PER_SECOND })
      const chunks: Blob[] = []
      recorder.ondataavailable = (event) => chunks.push(event.data)
      // [F1224-469] better to stop and say so than to lose what is being said
      recorder.onerror = () => {
        if (!over) events.fail()
      }
      recorder.start()
      current = { recorder, chunks, openedAt: performance.now() }
    }
    open()

    const endpointer = createEndpointer()
    let heardAt = performance.now()

    const sample = () => {
      analyser.getFloatTimeDomainData(samples)
      const level = Math.sqrt(samples.reduce((sum, v) => sum + v * v, 0) / samples.length)
      const now = performance.now()
      endpointer.threshold = events.latest().threshold ?? DEFAULT_THRESHOLD
      const event = endpointer.push(level, now)

      if (event === 'speechStart') {
        heardAt = now
        segmentStartedAt = Date.now()
        count(1)
        events.latest().onSpeechStart()
      }
      if (over || !current) return

      const done = current
      if (event === 'segmentEnd') {
        heardAt = now
        const startedAt = segmentStartedAt
        done.recorder.onstop = () =>
          send({ blob: new Blob(done.chunks, { type: done.recorder.mimeType }), startedAt })
        done.recorder.stop()
        open()
      }
      if (now - heardAt >= NO_SPEECH_MS) events.stop()
      else if (endpointer.idle && now - current.openedAt >= SILENT_RECORDER_MAX_MS) {
        current.recorder.stop()
        open()
      }
    }

    timer = setInterval(() => {
      try {
        sample()
      } catch {
        events.fail()
      }
    }, SAMPLE_MS)
  } catch (err) {
    release()
    throw err
  }

  return release
}

/**
 * [F1224-466] [F1224-469] [F1224-470] Hands-free capture. The permission is only
 * asked for by `start`, and every way of stopping really closes the microphone.
 */
export function useVoiceCapture(options: UseVoiceCaptureOptions): VoiceCapture {
  const [enabled, setEnabled] = useState(false)
  const [listening, setListening] = useState(false)
  const [track, setTrack] = useState<MediaStreamTrack | null>(null)
  const [error, setError] = useState<VoiceError | null>(null)
  const [hearing, setHearing] = useState(false)

  const browser = options.browser ?? defaultBrowser()
  // [F1224-466]
  const available =
    enabled && browser.mediaDevices?.getUserMedia !== undefined && browser.MediaRecorder !== undefined

  const latest = useRef({ options, browser, available })
  useLayoutEffect(() => {
    latest.current = { options, browser, available }
  })
  /** The accepted `start` that has not been stopped, if any. */
  const roundRef = useRef<{ release: () => void } | null>(null)

  const stop = useCallback(() => {
    const round = roundRef.current
    if (round === null) return
    roundRef.current = null
    round.release()
    setListening(false)
    setTrack(null)
    setHearing(false)
  }, [])

  const start = useCallback(() => {
    const { options, browser, available } = latest.current
    const { mediaDevices } = browser
    // [F1224-470]
    if (roundRef.current !== null || !available || !mediaDevices) return
    if (!options.channelOpen || document.visibilityState === 'hidden') return
    const round = { release: () => {} }
    roundRef.current = round
    setListening(true)
    setError(null)

    const giveUp = (reason: VoiceError) => {
      roundRef.current = null
      setListening(false)
      setError(reason)
    }

    const run = async () => {
      let stream: MediaStream
      try {
        stream = await mediaDevices.getUserMedia({
          audio: { echoCancellation: true, noiseSuppression: true },
        })
      } catch (err) {
        if (roundRef.current === round) giveUp(isDenied(err) ? 'permissionDenied' : 'failed')
        return
      }
      // [F1224-470] stopped or replaced while the permission was being asked for
      if (roundRef.current !== round) {
        stopTracks(stream)
        return
      }
      try {
        round.release = listen(stream, browser, {
          latest: () => latest.current.options,
          setError,
          setHearing,
          stop,
          fail: () => {
            stop()
            setError('failed')
          },
        })
        setTrack(stream.getAudioTracks()[0])
      } catch {
        giveUp('failed')
      }
    }
    void run()
  }, [stop])

  useEffect(() => {
    let gone = false
    void fetchVoiceEnabled().then((value) => {
      if (!gone) setEnabled(value)
    })
    return () => {
      gone = true
    }
  }, [])

  // [F1224-469] leaving the page
  useEffect(() => stop, [stop])

  // [F1224-469] the tab is hidden
  useEffect(() => {
    const onVisibility = () => {
      if (document.visibilityState === 'hidden') stop()
    }
    document.addEventListener('visibilitychange', onVisibility)
    return () => document.removeEventListener('visibilitychange', onVisibility)
  }, [stop])

  // [F1224-469] the control channel is gone
  useEffect(() => {
    if (!options.channelOpen) stop()
  }, [options.channelOpen, stop])

  return { available, listening, track, error, hearing, start, stop }
}
