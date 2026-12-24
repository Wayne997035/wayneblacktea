import { useTranslation } from 'react-i18next'
import { useVoiceCapture } from './useVoiceCapture'

interface UseVoiceChatOptions {
  channelOpen: boolean
}

// Voice on the chat page: voice mode is simply "capture is listening".
export function useVoiceChat({ channelOpen }: UseVoiceChatOptions) {
  const { i18n } = useTranslation()
  const zh = i18n.language.startsWith('zh')

  const capture = useVoiceCapture({
    lang: zh ? 'zh' : 'en',
    channelOpen,
    onText: () => {},
    onSpeechStart: () => {},
  })

  // [F1224-510]
  const toggle = () => {
    if (capture.listening) capture.stop()
    else capture.start()
  }

  return { available: capture.available, listening: capture.listening, track: capture.track, toggle }
}

export type VoiceChat = ReturnType<typeof useVoiceChat>
