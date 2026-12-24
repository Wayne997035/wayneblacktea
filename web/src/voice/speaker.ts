// Reads answers aloud with the browser's own voices. One turn (one call to
// speak) at a time, one segment queued in the browser at a time, so stopping
// leaves nothing behind. No text is ever logged.

import { toSpeechSegments } from './speechText'

export type SpeechLang = 'zh-TW' | 'en-US'
export type SpeakResult = 'done' | 'stopped' | 'noVoice' | 'failed'

export interface Speaker {
  speak: (text: string, lang: SpeechLang) => Promise<SpeakResult>
  stop: () => void
  /** Something is being read, or will be once the browser has its voices. [F1224-529] */
  busy: () => boolean
  /** Call inside a user gesture, before the first answer exists. */
  prime: () => void
  /** Everything still being read, or read until 2 s before `since` (epoch ms). */
  recentText: (since?: number) => string[]
  subscribe: (listener: (speaking: boolean) => void) => () => void
}

interface Turn {
  segments: string[]
  /** True once the first segment was handed to the browser. */
  audible: boolean
  endedAt: number | null
  stopWaiting: () => void
  resolve: (result: SpeakResult) => void
}

const VOICE_LIST_TIMEOUT_MS = 1000
const ECHO_WINDOW_MS = 2000

const ACCEPTED_TAGS: Record<SpeechLang, string[]> = {
  'zh-TW': ['zh-tw', 'cmn-tw', 'zh-hant-tw'],
  'en-US': ['en-us'],
}

/** An on-device voice first; never a voice of another language. */
function pickVoice(voices: SpeechSynthesisVoice[], lang: SpeechLang): SpeechSynthesisVoice | undefined {
  const matching = voices.filter((v) => ACCEPTED_TAGS[lang].includes(v.lang.replace(/_/g, '-').toLowerCase()))
  return matching.find((v) => v.localService) ?? matching[0]
}

export function createSpeaker(synth: SpeechSynthesis | undefined): Speaker {
  let current: Turn | null = null
  const heard: Turn[] = []
  const listeners = new Set<(speaking: boolean) => void>()

  const notify = (speaking: boolean) => listeners.forEach((listener) => listener(speaking))

  // [F1224-473] Every turn ends here. Once it is no longer `current`, its
  // events and its voice-list wait can do nothing more.
  const finish = (turn: Turn, result: SpeakResult) => {
    current = null
    turn.stopWaiting()
    if (turn.audible) {
      turn.endedAt = Date.now()
      notify(false)
    }
    turn.resolve(result)
  }

  const stop = () => {
    // Retire the turn before cancel(), which may fire its events synchronously.
    if (current) finish(current, 'stopped')
    synth?.cancel()
  }

  const begin = (turn: Turn, engine: SpeechSynthesis, lang: SpeechLang) => {
    const voice = pickVoice(engine.getVoices(), lang)
    if (!voice) return finish(turn, 'noVoice')
    if (turn.segments.length === 0) return finish(turn, 'done')

    let spokeAny = false
    const sayFrom = (index: number) => {
      if (current !== turn) return
      if (index >= turn.segments.length) return finish(turn, spokeAny ? 'done' : 'failed')
      const utterance = new SpeechSynthesisUtterance(turn.segments[index])
      utterance.voice = voice
      utterance.lang = lang
      utterance.onend = () => {
        if (current !== turn) return
        spokeAny = true
        sayFrom(index + 1)
      }
      utterance.onerror = (event) => {
        if (current !== turn) return
        if (event.error === 'canceled' || event.error === 'interrupted') finish(turn, 'stopped')
        else sayFrom(index + 1)
      }
      engine.speak(utterance)
    }

    turn.audible = true
    heard.push(turn)
    notify(true)
    sayFrom(0)
  }

  const speak = (text: string, lang: SpeechLang) => {
    if (current) stop()
    return new Promise<SpeakResult>((resolve) => {
      if (!synth) return resolve('noVoice')
      const turn: Turn = {
        segments: toSpeechSegments(text),
        audible: false,
        endedAt: null,
        stopWaiting: () => {},
        resolve,
      }
      current = turn
      if (synth.getVoices().length > 0) return begin(turn, synth, lang)

      // The list can load late. An event with a still empty list changes nothing.
      const onVoices = () => {
        if (synth.getVoices().length === 0) return
        turn.stopWaiting()
        begin(turn, synth, lang)
      }
      const timer = setTimeout(() => finish(turn, 'noVoice'), VOICE_LIST_TIMEOUT_MS)
      turn.stopWaiting = () => {
        clearTimeout(timer)
        synth.removeEventListener('voiceschanged', onVoices)
      }
      synth.addEventListener('voiceschanged', onVoices)
    })
  }

  // [F1224-473] Synchronous on purpose: browsers may only unlock speech from
  // inside the gesture itself.
  const prime = () => {
    if (!synth || current) return
    const utterance = new SpeechSynthesisUtterance(' ')
    utterance.volume = 0
    synth.speak(utterance)
  }

  // [F1224-474] Whole turns, including stopped ones: their sound may still be
  // in the recording being transcribed.
  const recentText = (since = Date.now()) =>
    heard
      .filter((turn) => turn.endedAt === null || turn.endedAt >= since - ECHO_WINDOW_MS)
      .flatMap((turn) => turn.segments)

  const subscribe = (listener: (speaking: boolean) => void) => {
    listeners.add(listener)
    return () => {
      listeners.delete(listener)
    }
  }

  return { speak, stop, busy: () => current !== null, prime, recentText, subscribe }
}
