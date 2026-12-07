/**
 * Tests that useCompleteTask and useCreateTask invalidate the new
 * dashboard query keys after a successful mutation, and that
 * useCompleteTask surfaces toast notifications on error.
 */
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { renderHook, act, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import React from 'react'
import { useCompleteTask, useCreateTask } from './useTasks'
import type { Toast } from '../stores/toastStore'

const apiFetchMock = vi.fn()
vi.mock('../lib/api', () => ({
  apiFetch: (...args: unknown[]) => apiFetchMock(...args),
}))

// Use vi.hoisted so the mocks are defined before vi.mock's hoisted factory
// runs (vi.mock is hoisted to the top of the file by Vitest).
const { addToastMock, removeToastMock } = vi.hoisted(() => ({
  addToastMock: vi.fn(),
  removeToastMock: vi.fn(),
}))

// Match the real Zustand store shape from web/src/stores/toastStore.ts so
// callers using either `useToastStore()` (no-arg destructure, as in
// useCompleteTask) or `useToastStore(selector)` (selector-style) both work.
//
// `toasts` is typed as `Toast[]` (re-using the real interface) so the mock
// state stays structurally identical to the production store — otherwise an
// inline `[]` literal would widen to `never[]` and drop optional fields like
// `duration?`, masking accidental signature drift.
vi.mock('../stores/toastStore', () => {
  const state = {
    toasts: [] as Toast[],
    addToast: addToastMock,
    removeToast: removeToastMock,
  }
  return {
    useToastStore: <T,>(selector?: (s: typeof state) => T): T | typeof state =>
      selector ? selector(state) : state,
  }
})

function makeWrapper() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const Wrapper = ({ children }: { children: React.ReactNode }) =>
    React.createElement(QueryClientProvider, { client: queryClient }, children)
  return { Wrapper, queryClient }
}

describe('useCompleteTask invalidations', () => {
  beforeEach(() => apiFetchMock.mockReset())

  it('invalidates dashboard/stats and dashboard/automation-feed on success', async () => {
    const { Wrapper, queryClient } = makeWrapper()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    apiFetchMock.mockResolvedValueOnce({ id: 'task-1', status: 'completed' })

    const { result } = renderHook(() => useCompleteTask(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate('task-1')
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    const calledKeys = invalidateSpy.mock.calls.map((c) => JSON.stringify((c[0] as { queryKey: unknown[] }).queryKey))
    expect(calledKeys).toContain(JSON.stringify(['dashboard', 'stats']))
    expect(calledKeys).toContain(JSON.stringify(['dashboard', 'automation-feed']))
  })
})

describe('useCreateTask invalidations', () => {
  beforeEach(() => apiFetchMock.mockReset())

  it('invalidates dashboard/stats and dashboard/automation-feed on success', async () => {
    const { Wrapper, queryClient } = makeWrapper()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    apiFetchMock.mockResolvedValueOnce({ id: 'new-task', status: 'pending' })

    const { result } = renderHook(() => useCreateTask(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ title: 'Test task', priority: 2 })
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    const calledKeys = invalidateSpy.mock.calls.map((c) => JSON.stringify((c[0] as { queryKey: unknown[] }).queryKey))
    expect(calledKeys).toContain(JSON.stringify(['dashboard', 'stats']))
    expect(calledKeys).toContain(JSON.stringify(['dashboard', 'automation-feed']))
  })

  it("F1207-64 useCreateTask invalidates ['tasks'] so useAllTasks lists refresh", async () => {
    const { Wrapper, queryClient } = makeWrapper()
    queryClient.setQueryData(['tasks', 'active'], [])
    queryClient.setQueryData(['tasks', 'all'], [])
    queryClient.setQueryData(['knowledge'], [])
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    apiFetchMock.mockResolvedValueOnce({ id: 'new-task', status: 'pending' })

    const { result } = renderHook(() => useCreateTask(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ title: 'Test task', priority: 2 })
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    expect(queryClient.getQueryState(['tasks', 'active'])?.isInvalidated).toBe(true)
    expect(queryClient.getQueryState(['tasks', 'all'])?.isInvalidated).toBe(true)
    // An unrelated key must not be touched (a blanket invalidateQueries() would flip it).
    expect(queryClient.getQueryState(['knowledge'])?.isInvalidated).toBe(false)

    const calledKeys = invalidateSpy.mock.calls.map((c) => JSON.stringify((c[0] as { queryKey: unknown[] }).queryKey))
    expect(calledKeys).toContain(JSON.stringify(['tasks']))
  })

  it("F1207-64 useCreateTask does not invalidate ['tasks'] when the POST fails", async () => {
    const { Wrapper, queryClient } = makeWrapper()
    queryClient.setQueryData(['tasks', 'active'], [])

    apiFetchMock.mockRejectedValueOnce(new Error('500: server error'))

    const { result } = renderHook(() => useCreateTask(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ title: 'Test task', priority: 2 })
    })

    await waitFor(() => expect(result.current.isError).toBe(true))

    expect(queryClient.getQueryState(['tasks', 'active'])?.isInvalidated).toBe(false)
  })
})

describe('useCompleteTask onError toast', () => {
  beforeEach(() => {
    apiFetchMock.mockReset()
    addToastMock.mockReset()
  })

  it('exposes isError state and surfaces an error toast when the API call fails', async () => {
    const { Wrapper } = makeWrapper()
    apiFetchMock.mockRejectedValueOnce(new Error('500: server error'))

    const { result } = renderHook(() => useCompleteTask(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate('task-1')
    })

    await waitFor(() => expect(result.current.isError).toBe(true))
    expect(result.current.error).toBeInstanceOf(Error)

    // The hook's onError handler MUST also surface a user-visible toast so the
    // failure does not silently swallow. The payload mirrors the literal in
    // useTasks.ts (hooks/useTasks.ts:68) — kept as a concrete value (not
    // `expect.anything()`) so any drift in the message will fail this test.
    expect(addToastMock).toHaveBeenCalledTimes(1)
    expect(addToastMock).toHaveBeenCalledWith({
      type: 'error',
      message: 'Could not complete task. Try again.',
    })
  })
})
