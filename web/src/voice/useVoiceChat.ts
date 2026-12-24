import { useTranslation } from 'react-i18next'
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
  const { i18n } = useTranslation()
  const zh = i18n.language.startsWith('zh')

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
    else capture.start()
  }

  return {
    available: capture.available,
    listening: capture.listening,
    track: capture.track,
    error: capture.error,
    toggle,
  }
}

export type VoiceChat = ReturnType<typeof useVoiceChat>
