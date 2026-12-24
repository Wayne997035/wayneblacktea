import { useCallback, useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { createSpeaker } from './speaker'
import { isEcho } from './speechText'
import { useVoiceCapture } from './useVoiceCapture'

/** [F1224-517] Loudness needed while reading aloud, so the loudspeaker is not heard as
 * the user. Not yet tried on a device. */
export const SPEAKING_THRESHOLD = 0.06

interface UseVoiceChatOptions {
  channelOpen: boolean
  /** The page's one way out for a message. False: nothing was sent. */
  sendText: (text: string) => boolean
  /** Keeps what could not be sent. */
  keepText: (text: string) => void
  /** An answer is being waited for. */
  running: boolean
}

// Voice on the chat page: voice mode is simply "capture is listening".
export function useVoiceChat({ channelOpen, running, sendText, keepText }: UseVoiceChatOptions) {
  const { t, i18n } = useTranslation()
  const zh = i18n.language.startsWith('zh')
  // one speaker per visit to the page
  const [speaker] = useState(() => createSpeaker(window.speechSynthesis))
  // [F1224-516] about reading aloud; "no voice" is said once per visit
  const [notice, setNotice] = useState<'noVoice' | 'speakFailed' | null>(null)
  const saidNoVoice = useRef(false)
  const [speaking, setSpeaking] = useState(false)
  useEffect(() => speaker.subscribe(setSpeaking), [speaker])
  // [F1224-519] the last press was "stop": nothing asks the user to try again
  const [stoppedByUser, setStoppedByUser] = useState(false)

  const capture = useVoiceCapture({
    lang: zh ? 'zh' : 'en',
    channelOpen,
    // [F1224-512] what was said goes the same way as what was typed
    onText: (text, startedAt) => {
      // [F1224-517] our own voice, picked up again: dropped without a word
      if (isEcho(text, speaker.recentText(startedAt))) return
      // [F1224-513] still waiting for an answer: the words are not thrown away
      if (!sendText(text)) keepText(text)
    },
    // [F1224-520] quiet the moment the user starts, [F1224-529] also when the answer
    // is not heard yet. Not otherwise: stop() would also cancel the utterance that
    // unlocks sound. The run in flight is left alone.
    onSpeechStart: () => {
      if (speaker.busy()) speaker.stop()
    },
    threshold: speaking ? SPEAKING_THRESHOLD : undefined,
  })

  // [F1224-515] The next question, typed, spoken or asked again, ends the reading.
  // Capture ending by itself does not.
  useEffect(() => {
    if (running) speaker.stop()
  }, [running, speaker])
  // [F1224-515] leaving the page
  useEffect(() => () => speaker.stop(), [speaker])
  // [F1224-515] closing it: a browser may go on reading after the page is gone
  useEffect(() => {
    window.addEventListener('pagehide', speaker.stop)
    return () => window.removeEventListener('pagehide', speaker.stop)
  }, [speaker])

  // [F1224-510]
  const toggle = () => {
    setNotice(null)
    setStoppedByUser(capture.listening)
    if (capture.listening) {
      capture.stop()
      speaker.stop()
    } else {
      // [F1224-514] first, and inside the press: some browsers only unlock sound then
      speaker.prime()
      capture.start()
    }
  }

  // [F1224-514] a proposal is read in our own words, never the server's
  const speakAnswer = useCallback(
    (text: string, proposal: boolean) => {
      void speaker.speak(proposal ? t('approvals.chatProposed') : text, zh ? 'zh-TW' : 'en-US').then((result) => {
        if (result === 'done') setNotice(null)
        else if (result === 'failed') setNotice('speakFailed')
        else if (result === 'noVoice' && !saidNoVoice.current) {
          saidNoVoice.current = true
          setNotice('noVoice')
        }
      })
    },
    [speaker, t, zh],
  )

  // [F1224-525] an answer that arrived while the user was still speaking
  const heldRef = useRef<{ text: string; proposal: boolean } | null>(null)
  const read = (text: string, proposal: boolean) => {
    // [F1224-515] only answers that arrive while voice mode is on
    if (!capture.listening) return
    // reading now would get into the recording, and the louder threshold would cut it off
    if (capture.hearing) heldRef.current = { text, proposal }
    else speakAnswer(text, proposal)
  }
  // [F1224-525] Read once nothing was said after all. Dropped when the next question
  // is on its way or listening has stopped, even if hearing ended in the same redraw.
  useEffect(() => {
    const held = heldRef.current
    if (running || !capture.listening) heldRef.current = null
    else if (!capture.hearing && held !== null) {
      heldRef.current = null
      speakAnswer(held.text, held.proposal)
    }
  }, [running, capture.listening, capture.hearing, speakAnswer])

  // [F1224-519] "say it again" only makes sense while the microphone is still on
  let error: 'permissionDenied' | 'failed' | 'micOff' | null = capture.error
  if (stoppedByUser) error = null
  else if (error === 'failed' && !capture.listening) error = 'micOff'

  return {
    available: capture.available,
    listening: capture.listening,
    track: capture.track,
    hearing: capture.hearing,
    error,
    notice,
    speaking,
    toggle,
    read,
    hush: speaker.stop,
  }
}

export type VoiceChat = ReturnType<typeof useVoiceChat>
