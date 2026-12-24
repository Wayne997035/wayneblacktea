import { useTranslation } from 'react-i18next'
import { useVoiceCapture } from './useVoiceCapture'

interface UseVoiceChatOptions {
  channelOpen: boolean
  /** The page's one way out for a message. False: nothing was sent. */
  sendText: (text: string) => boolean
}

// Voice on the chat page: voice mode is simply "capture is listening".
export function useVoiceChat({ channelOpen, sendText }: UseVoiceChatOptions) {
  const { i18n } = useTranslation()
  const zh = i18n.language.startsWith('zh')

  const capture = useVoiceCapture({
    lang: zh ? 'zh' : 'en',
    channelOpen,
    // [F1224-512] what was said goes the same way as what was typed
    onText: (text) => {
      sendText(text)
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
