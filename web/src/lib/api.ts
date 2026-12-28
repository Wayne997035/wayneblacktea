import { useAuthStore } from '../stores/authStore'

const BASE = import.meta.env.VITE_API_BASE_URL ?? ''

/** An HTTP response outside 2xx. Branch on `status`, not on the message text. */
export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

export async function loginWithKey(key: string): Promise<void> {
  const res = await fetch(`${BASE}/api/session`, {
    method: 'POST',
    credentials: 'include',
    headers: { 'X-API-Key': key },
  })
  if (!res.ok) {
    throw new ApiError(res.status, `${res.status}`)
  }
}

export async function apiFetch<T>(path: string, init?: RequestInit): Promise<T> {
  const opts: RequestInit = {
    ...init,
    credentials: 'include',
    headers: { 'Content-Type': 'application/json', ...init?.headers },
  }

  const res = await fetch(`${BASE}${path}`, opts)

  if (res.status === 401) {
    useAuthStore.getState().setStatus('unauthenticated')
    throw new ApiError(401, '401: session expired')
  }

  if (!res.ok) throw new ApiError(res.status, `${res.status}: ${await res.text()}`)
  // [F1224-280] 204 has no body; parsing it would turn a success into a failure.
  if (res.status === 204) return undefined as T
  return res.json() as Promise<T>
}

/**
 * Like apiFetch, but also returns the JSON body for the listed non-2xx
 * statuses (e.g. 503 carrying a health verdict). 401 handling is identical.
 */
export async function apiFetchAllowStatus<T>(path: string, allowed: readonly number[]): Promise<T> {
  // [F1203-59]
  const res = await fetch(`${BASE}${path}`, {
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
  })

  if (res.status === 401) {
    useAuthStore.getState().setStatus('unauthenticated')
    throw new Error('401: session expired')
  }

  if (res.ok || allowed.includes(res.status)) return res.json() as Promise<T>
  throw new Error(`${res.status}: ${await res.text()}`)
}
