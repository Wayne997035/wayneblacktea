import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { renderHook, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import React from 'react'

import { useLLMHealth } from './useLLMHealth'
import { useAuthStore } from '../stores/authStore'

function makeWrapper() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return ({ children }: { children: React.ReactNode }) =>
    React.createElement(QueryClientProvider, { client: queryClient }, children)
}

function mockFetch(status: number, body: unknown) {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockResolvedValue({
      ok: status >= 200 && status < 300,
      status,
      json: async () => body,
      text: async () => JSON.stringify(body),
    }),
  )
}

describe('useLLMHealth', () => {
  beforeEach(() => {
    useAuthStore.setState({ status: 'authenticated' })
  })
  afterEach(() => {
    vi.unstubAllGlobals()
  })

  it('reads the body of a 503 degraded response', async () => {
    // [F1203-59]
    mockFetch(503, {
      status: 'degraded',
      providers: [{ provider: 'groq', model: 'no-such-model', sustained: true, last_reason: 'http_404' }],
    })
    const { result } = renderHook(() => useLLMHealth(), { wrapper: makeWrapper() })
    await waitFor(() => expect(result.current.data?.status).toBe('degraded'))
    expect(result.current.isError).toBe(false)
  })

  it('401 marks the session unauthenticated', async () => {
    // [F1203-59]
    mockFetch(401, {})
    const { result } = renderHook(() => useLLMHealth(), { wrapper: makeWrapper() })
    await waitFor(() => expect(result.current.isError).toBe(true), { timeout: 3000 })
    expect(useAuthStore.getState().status).toBe('unauthenticated')
  })

  it('non-allowed status is an error', async () => {
    // [F1203-59]
    mockFetch(500, {})
    const { result } = renderHook(() => useLLMHealth(), { wrapper: makeWrapper() })
    await waitFor(() => expect(result.current.isError).toBe(true), { timeout: 3000 })
  })
})
