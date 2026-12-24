import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createElement } from 'react'
import type { ReactNode } from 'react'
import { act, renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { usePersona } from './usePersona'
import type { Persona } from '../types/api'

vi.mock('../lib/api', async (original) => ({ ...(await original<typeof import('../lib/api')>()), apiFetch: vi.fn() }))
import { apiFetch } from '../lib/api'

const KEY = ['control', 'persona']

const stored: Persona = {
  directness: 0.333,
  humor: 0.111,
  verbosity: 'detailed',
  initiative: 0.222,
  challenge_level: 0.444,
  context_mode: 'exploration',
}

let get: () => Promise<unknown>
let put: () => Promise<unknown>

const puts = () => vi.mocked(apiFetch).mock.calls.filter(([, init]) => init?.method === 'PUT')

beforeEach(() => {
  get = () => Promise.resolve(stored)
  put = () => Promise.resolve({ ...stored, humor: 0.6 })
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockImplementation((_path: string, init?: RequestInit) =>
    init?.method === 'PUT' ? put() : get(),
  )
})

function setup() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 30_000 } },
  })
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children)
  return { client, wrapper, ...renderHook(() => usePersona(), { wrapper }) }
}

// [F1224-382] one PUT per save, and the cache holds what the server answered.
describe('usePersona', () => {
  it('sends one PUT when save is called twice before the answer', async () => {
    let answer: (v: unknown) => void = () => {}
    put = () => new Promise((resolve) => (answer = resolve))
    const { result } = setup()
    await waitFor(() => expect(result.current.query.data).toEqual(stored))

    act(() => {
      result.current.save({ ...stored, humor: 0.6 })
      result.current.save({ ...stored, humor: 0.6 })
    })
    await waitFor(() => expect(result.current.mutation.isPending).toBe(true))
    act(() => result.current.save({ ...stored, humor: 0.6 }))

    expect(puts()).toHaveLength(1)
    expect(puts()[0][0]).toBe('/api/control/persona')
    expect(JSON.parse(String(puts()[0][1]?.body))).toEqual({ ...stored, humor: 0.6 })
    await act(async () => answer({ ...stored, humor: 0.6 }))
  })

  it('can save again after the first save has finished, also after a failure', async () => {
    put = () => Promise.reject(new Error('500'))
    const { result } = setup()
    await waitFor(() => expect(result.current.query.data).toEqual(stored))

    act(() => result.current.save(stored))
    await waitFor(() => expect(result.current.mutation.isError).toBe(true))
    put = () => Promise.resolve(stored)
    act(() => result.current.save(stored))
    await waitFor(() => expect(result.current.mutation.isSuccess).toBe(true))

    expect(puts()).toHaveLength(2)
  })

  it('puts the answer of the PUT into the cache without reading again', async () => {
    // The server's answer differs from what was sent, so only the answer can pass.
    const answered: Persona = { ...stored, humor: 0.65 }
    put = () => Promise.resolve(answered)
    const { result, client } = setup()
    await waitFor(() => expect(result.current.query.data).toEqual(stored))

    act(() => result.current.save({ ...stored, humor: 0.6 }))
    await waitFor(() => expect(result.current.query.data).toEqual(answered))

    expect(client.getQueryData(KEY)).toEqual(answered)
    expect(vi.mocked(apiFetch).mock.calls).toHaveLength(2)
  })

  it('drops a read that was on its way when the save finished', async () => {
    const { result, client } = setup()
    await waitFor(() => expect(result.current.query.data).toEqual(stored))
    let late: (v: unknown) => void = () => {}
    get = () => new Promise((resolve) => (late = resolve))
    act(() => {
      void client.refetchQueries({ queryKey: KEY })
    })

    act(() => result.current.save({ ...stored, humor: 0.6 }))
    await waitFor(() => expect(result.current.mutation.isSuccess).toBe(true))
    await act(async () => late(stored))

    expect(client.getQueryData(KEY)).toEqual({ ...stored, humor: 0.6 })
  })

  it('reads again when remounted within the stale time', async () => {
    const first = setup()
    await waitFor(() => expect(first.result.current.query.data).toEqual(stored))
    first.unmount()
    renderHook(() => usePersona(), { wrapper: first.wrapper })
    await waitFor(() => expect(vi.mocked(apiFetch).mock.calls).toHaveLength(2))
  })

  it.each<[string, unknown]>([
    ['no body', undefined],
    ['a missing field', { ...stored, humor: undefined }],
    ['a number as text', { ...stored, directness: '0.3' }],
    ['an unknown verbosity', { ...stored, verbosity: 'chatty' }],
    ['an unknown mode', { ...stored, context_mode: 'party' }],
  ])('treats an answer with %s as a failed read', async (_name, body) => {
    get = () => Promise.resolve(body ?? null)
    const { result } = setup()
    await waitFor(() => expect(result.current.query.isError).toBe(true))
    expect(result.current.query.data).toBeUndefined()
  })
})
