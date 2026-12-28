import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError, apiFetch } from './api'
import { useAuthStore } from '../stores/authStore'

beforeEach(() => {
  useAuthStore.setState({ status: 'authenticated' })
})

afterEach(() => {
  vi.unstubAllGlobals()
})

function respond(res: Response) {
  vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(res)))
}

async function failure(promise: Promise<unknown>): Promise<ApiError> {
  const err: unknown = await promise.then(
    () => null,
    (e: unknown) => e,
  )
  expect(err).toBeInstanceOf(ApiError)
  return err as ApiError
}

describe('apiFetch', () => {
  // [F1224-280]
  it('apiFetch returns undefined on 204', async () => {
    respond(new Response(null, { status: 204 }))
    await expect(apiFetch('/api/session', { method: 'DELETE' })).resolves.toBeUndefined()
  })

  // [F1224-280]
  it('throws the status with the same message as before', async () => {
    respond(new Response('nope', { status: 409 }))
    const err = await failure(apiFetch('/api/x'))
    expect(err.status).toBe(409)
    expect(err.message).toBe('409: nope')
  })

  // [F1224-280]
  it('keeps the session-expired error on 401', async () => {
    respond(new Response('x', { status: 401 }))
    const err = await failure(apiFetch('/api/x'))
    expect(err.status).toBe(401)
    expect(err.message).toBe('401: session expired')
    expect(useAuthStore.getState().status).toBe('unauthenticated')
  })
})
