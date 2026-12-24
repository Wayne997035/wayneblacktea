import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { createSpeaker } from './speaker'
import { useVoiceCapture } from './useVoiceCapture'

interface UseVoiceChatOptions {
  channelOpen: boolean
  /** The page's one way out for a message. False: nothing was sent. */
  sendText: (text: string) => boolean
  /** Keeps what could not be sent. */
  keepText: (text: string) => void
}

// Voice on the chat page: voice mode is simply "capture is listening".
export function useVoiceChat({ channelOpen, sendText, keepText }: UseVoiceChatOptions) {
  const { t, i18n } = useTranslation()
  const zh = i18n.language.startsWith('zh')
  // one speaker per visit to the page
  const [speaker] = useState(() => createSpeaker(window.speechSynthesis))

  const capture = useVoiceCapture({
    lang: zh ? 'zh' : 'en',
    channelOpen,
    // [F1224-512] what was said goes the same way as what was typed
    onText: (text) => {
      // [F1224-513] still waiting for an answer: the words are not thrown away
      if (!sendText(text)) keepText(text)
    },
    onSpeechStart: () => {},
  })

  // [F1224-510]
  const toggle = () => {
    if (capture.listening) capture.stop()
    else {
      // [F1224-514] first, and inside the press: some browsers only unlock sound then
      speaker.prime()
      capture.start()
    }
  }

  // [F1224-514] a proposal is read in our own words, never the server's
  const read = (text: string, proposal: boolean) => {
    void speaker.speak(proposal ? t('approvals.chatProposed') : text, zh ? 'zh-TW' : 'en-US')
  }

  return {
    available: capture.available,
    listening: capture.listening,
    track: capture.track,
    error: capture.error,
    toggle,
    read,
  }
}

export type VoiceChat = ReturnType<typeof useVoiceChat>
