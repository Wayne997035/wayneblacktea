import { apiFetch } from '../lib/api'

/** [F1224-540] Images are off unless the server says `true`; any failure means off. */
export async function fetchImageEnabled(): Promise<boolean> {
  try {
    const res = await apiFetch<{ enabled?: unknown }>('/api/presence/images')
    return res.enabled === true
  } catch {
    return false
  }
}

/**
 * [F1224-541] Hands one prepared JPEG to the server and returns the id that goes
 * with the question; apiFetch handles a 401.
 */
export async function uploadImage(blob: Blob, signal: AbortSignal): Promise<string> {
  const res = await apiFetch<{ image_id?: unknown }>('/api/presence/images', {
    method: 'POST',
    body: blob,
    headers: { 'Content-Type': 'image/jpeg' },
    signal,
  })
  if (typeof res.image_id !== 'string' || res.image_id === '') throw new Error('malformed image response')
  return res.image_id
}
