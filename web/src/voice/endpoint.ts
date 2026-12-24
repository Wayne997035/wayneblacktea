// [F1224-468] Cuts a stream of loudness readings into spoken segments. Pure: no
// browser API, the caller supplies both the level and the time.

/** Voice that has to add up before it counts as speech; less is noise. */
export const SPEECH_START_MS = 300
/** Silence after which voice that never reached SPEECH_START_MS is dropped. */
export const CANDIDATE_SILENCE_MS = 300
/** Silence that ends a segment. */
export const SEGMENT_END_SILENCE_MS = 1500
/** Longest segment, counted from speechStart. */
export const MAX_SEGMENT_MS = 30_000
/** RMS level (0..1) from which a reading counts as voice. */
export const DEFAULT_THRESHOLD = 0.02
/** Most voice one reading can stand for, so that a late timer cannot turn a click into speech. */
const MAX_SAMPLE_GAP_MS = 100

export type EndpointEvent = 'none' | 'speechStart' | 'segmentEnd' | 'discard'

export interface Endpointer {
  push: (level: number, timeMs: number) => EndpointEvent
  /** No segment in progress and no candidate voice adding up. */
  readonly idle: boolean
  threshold: number
}

export function createEndpointer(options: { threshold?: number } = {}): Endpointer {
  let previous: number | null = null
  /** Last reading with voice in the current candidate or segment. */
  let lastVoice: number | null = null
  let voiced = 0
  let startedAt: number | null = null

  const reset = () => {
    lastVoice = null
    voiced = 0
    startedAt = null
  }

  return {
    threshold: options.threshold ?? DEFAULT_THRESHOLD,
    get idle() {
      return startedAt === null && lastVoice === null
    },
    push(level, timeMs) {
      const gap = previous === null ? 0 : Math.min(timeMs - previous, MAX_SAMPLE_GAP_MS)
      previous = timeMs
      const speaking = level >= this.threshold
      if (speaking) lastVoice = timeMs

      if (startedAt !== null) {
        const quiet = lastVoice !== null && timeMs - lastVoice >= SEGMENT_END_SILENCE_MS
        if (quiet || timeMs - startedAt >= MAX_SEGMENT_MS) {
          reset()
          return 'segmentEnd'
        }
        return 'none'
      }

      if (speaking) {
        voiced += gap
        if (voiced >= SPEECH_START_MS) {
          startedAt = timeMs
          return 'speechStart'
        }
      } else if (lastVoice !== null && timeMs - lastVoice >= CANDIDATE_SILENCE_MS) {
        reset()
        return 'discard'
      }
      return 'none'
    },
  }
}
