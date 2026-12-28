// Test helper: fake microphone, recorder, audio level and speech synthesis,
// installed on the globals so that pages run the real capture and speaker.

export class FakeMicTrack extends EventTarget {
  readyState: MediaStreamTrackState = 'live'
  muted = false
  stopCalls = 0
  stop() {
    this.stopCalls++
    this.readyState = 'ended'
  }
  /** The system mutes the microphone. */
  mute() {
    this.muted = true
    this.dispatchEvent(new Event('mute'))
  }
}

export class FakeSpokenUtterance {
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

export const fakeVoice = (lang: string): SpeechSynthesisVoice => ({
  name: lang,
  lang,
  localService: true,
  default: false,
  voiceURI: lang,
})

export interface FakeVoiceBrowser {
  /** Loudness the microphone hears right now. */
  level: number
  /** 'allow', 'hold' (answer later with `allow`), or the error name to refuse with. */
  permission: string
  /** Answers the held permission requests. */
  allow: () => void
  /** One entry per getUserMedia call: what had been handed to the synthesizer by then. */
  asked: FakeSpokenUtterance[][]
  tracks: FakeMicTrack[]
  voices: SpeechSynthesisVoice[]
  /** The list of voices has finished loading: fills it and tells the page. */
  loadVoices: (voices: SpeechSynthesisVoice[]) => void
  uttered: FakeSpokenUtterance[]
  cancels: number
  /** Texts read aloud; the silent unlocking utterance is left out. */
  spoken: () => string[]
  /** Ends, or fails, the segment that was handed over last. */
  finishSpeech: () => void
  failSpeech: () => void
  restore: () => void
}

/** Puts `value` on `target` and returns how to take it off again. */
function install(target: object, name: string, value: unknown): () => void {
  const before = Object.getOwnPropertyDescriptor(target, name)
  Object.defineProperty(target, name, { configurable: true, writable: true, value })
  return () => {
    if (before) Object.defineProperty(target, name, before)
    else Reflect.deleteProperty(target, name)
  }
}

export function installFakeVoiceBrowser(): FakeVoiceBrowser {
  const held: (() => void)[] = []
  const voiceListeners = new Set<() => void>()
  const last = () => fake.uttered[fake.uttered.length - 1]
  const fake: FakeVoiceBrowser = {
    level: 0,
    permission: 'allow',
    allow: () => held.splice(0).forEach((answer) => answer()),
    asked: [],
    tracks: [],
    voices: [fakeVoice('zh-TW'), fakeVoice('en-US')],
    loadVoices: (voices) => {
      fake.voices = voices
      voiceListeners.forEach((listener) => listener())
    },
    uttered: [],
    cancels: 0,
    spoken: () => fake.uttered.filter((u) => u.volume !== 0).map((u) => u.text),
    finishSpeech: () => last()?.onend?.(),
    failSpeech: () => last()?.onerror?.({ error: 'synthesis-failed' }),
    restore: () => restores.forEach((restore) => restore()),
  }

  const getUserMedia = () => {
    fake.asked.push([...fake.uttered])
    const stream = () => {
      const track = new FakeMicTrack()
      fake.tracks.push(track)
      return { getTracks: () => [track], getAudioTracks: () => [track] }
    }
    if (fake.permission === 'hold')
      return new Promise((resolve) => held.push(() => resolve(stream())))
    if (fake.permission !== 'allow') return Promise.reject(new DOMException('refused', fake.permission))
    return Promise.resolve(stream())
  }

  class Recorder {
    static isTypeSupported = (type: string) => type.startsWith('audio/webm')
    state: RecordingState = 'inactive'
    ondataavailable: ((event: { data: Blob }) => void) | null = null
    onstop: (() => void) | null = null
    onerror: (() => void) | null = null
    start() {
      this.state = 'recording'
    }
    get mimeType() {
      return 'audio/webm'
    }
    stop() {
      if (this.state === 'inactive') return
      this.state = 'inactive'
      queueMicrotask(() => {
        this.ondataavailable?.({ data: new Blob(['x'], { type: this.mimeType }) })
        this.onstop?.()
      })
    }
  }

  class Context {
    resume = () => Promise.resolve()
    close = () => Promise.resolve()
    createMediaStreamSource() {
      return { connect: () => {} }
    }
    createAnalyser() {
      return { fftSize: 2048, getFloatTimeDomainData: (samples: Float32Array) => samples.fill(fake.level) }
    }
  }

  const synth = {
    getVoices: () => fake.voices,
    speak: (utterance: FakeSpokenUtterance) => fake.uttered.push(utterance),
    cancel: () => {
      fake.cancels++
    },
    addEventListener: (_type: 'voiceschanged', listener: () => void) => voiceListeners.add(listener),
    removeEventListener: (_type: 'voiceschanged', listener: () => void) => voiceListeners.delete(listener),
  }

  const restores = [
    install(navigator, 'mediaDevices', { getUserMedia }),
    install(window, 'MediaRecorder', Recorder),
    install(window, 'AudioContext', Context),
    install(window, 'speechSynthesis', synth),
    install(globalThis, 'SpeechSynthesisUtterance', FakeSpokenUtterance),
  ]
  return fake
}
