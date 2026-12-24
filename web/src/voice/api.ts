import { apiFetch } from '../lib/api'

export type VoiceLang = 'zh' | 'en'

/** [F1224-466] Voice is off unless the server says `true`; any failure means off. */
export async function fetchVoiceEnabled(): Promise<boolean> {
  try {
    const res = await apiFetch<{ enabled?: unknown }>('/api/voice')
    return res.enabled === true
  } catch {
    return false
  }
}

/**
 * [F1224-471] Sends one recorded segment and returns what was heard ('' for
 * silence). The audio is not kept anywhere; apiFetch handles a 401.
 */
export async function transcribe(blob: Blob, lang: VoiceLang): Promise<string> {
  const res = await apiFetch<{ text?: unknown }>(`/api/voice/transcriptions?lang=${lang}`, {
    method: 'POST',
    body: blob,
    headers: { 'Content-Type': blob.type },
  })
  if (typeof res.text !== 'string') throw new Error('malformed transcription response')
  return res.text
}
