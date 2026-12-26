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
