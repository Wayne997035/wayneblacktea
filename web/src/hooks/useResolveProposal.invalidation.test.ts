/**
 * Tests that useResolveProposal and useConfirmBatchProposals invalidate the
 * goals/projects/context-today query keys after a successful mutation.
 *
 * Goal/project proposals now create real rows server-side (766916a,
 * 198b814); without these invalidations the UI would stay stale until a
 * manual refresh even though the record was created.
 */
import { describe, it, expect, vi, beforeEach } from 'vitest'
import { renderHook, act, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import React from 'react'
import { useResolveProposal } from './useResolveProposal'
import { useConfirmBatchProposals } from './useConfirmBatchProposals'

const apiFetchMock = vi.fn()
vi.mock('../lib/api', () => ({
  apiFetch: (...args: unknown[]) => apiFetchMock(...args),
}))

function makeWrapper() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  const Wrapper = ({ children }: { children: React.ReactNode }) =>
    React.createElement(QueryClientProvider, { client: queryClient }, children)
  return { Wrapper, queryClient }
}

function calledKeysOf(spy: { mock: { calls: unknown[][] } }) {
  return spy.mock.calls.map((c: unknown[]) => JSON.stringify((c[0] as { queryKey: unknown[] }).queryKey))
}

describe('useResolveProposal invalidations', () => {
  beforeEach(() => apiFetchMock.mockReset())

  it('invalidates goals, projects, and context/today on success', async () => {
    const { Wrapper, queryClient } = makeWrapper()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    apiFetchMock.mockResolvedValueOnce({ proposal: { id: 'p-1', type: 'goal' } })

    const { result } = renderHook(() => useResolveProposal(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ id: 'p-1', action: 'accept' })
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    const calledKeys = calledKeysOf(invalidateSpy)
    expect(calledKeys).toContain(JSON.stringify(['goals']))
    expect(calledKeys).toContain(JSON.stringify(['projects']))
    expect(calledKeys).toContain(JSON.stringify(['context', 'today']))
    // pre-existing keys must still be invalidated (no regression)
    expect(calledKeys).toContain(JSON.stringify(['proposals', 'pending']))
    expect(calledKeys).toContain(JSON.stringify(['proposals', 'all']))
    expect(calledKeys).toContain(JSON.stringify(['knowledge']))
    expect(calledKeys).toContain(JSON.stringify(['dashboard', 'stats']))
    expect(calledKeys).toContain(JSON.stringify(['dashboard', 'automation-feed']))
  })

  it('[F1003-15] invalidates both decisions and decisions-feed on success', async () => {
    const { Wrapper, queryClient } = makeWrapper()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    apiFetchMock.mockResolvedValueOnce({ proposal: { id: 'p-1', type: 'decision' } })

    const { result } = renderHook(() => useResolveProposal(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ id: 'p-1', action: 'accept' })
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    const calledKeys = calledKeysOf(invalidateSpy)
    expect(calledKeys).toContain(JSON.stringify(['decisions']))
    expect(calledKeys).toContain(JSON.stringify(['decisions-feed']))
  })

  it("[F205-16] marks a cached ['tasks', filter] list query invalidated on success", async () => {
    const { Wrapper, queryClient } = makeWrapper()
    // The cached key is the one useAllTasks owns: ['tasks', statusFilter]. Asserting
    // its isInvalidated flag (not just the key the hook passed) proves the
    // ['tasks'] prefix really reaches it.
    queryClient.setQueryData(['tasks', 'active'], [])
    expect(queryClient.getQueryState(['tasks', 'active'])?.isInvalidated).toBe(false)

    apiFetchMock.mockResolvedValueOnce({ proposal: { id: 'p-1', type: 'task' } })

    const { result } = renderHook(() => useResolveProposal(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ id: 'p-1', action: 'accept' })
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    expect(queryClient.getQueryState(['tasks', 'active'])?.isInvalidated).toBe(true)
  })
})

describe('useConfirmBatchProposals invalidations', () => {
  beforeEach(() => apiFetchMock.mockReset())

  it('invalidates goals, projects, and context/today on success', async () => {
    const { Wrapper, queryClient } = makeWrapper()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    apiFetchMock.mockResolvedValueOnce({ results: [{ id: 'p-1', ok: true }] })

    const { result } = renderHook(() => useConfirmBatchProposals(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ ids: ['p-1'], action: 'accept' })
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    const calledKeys = calledKeysOf(invalidateSpy)
    expect(calledKeys).toContain(JSON.stringify(['goals']))
    expect(calledKeys).toContain(JSON.stringify(['projects']))
    expect(calledKeys).toContain(JSON.stringify(['context', 'today']))
    // pre-existing keys must still be invalidated (no regression)
    expect(calledKeys).toContain(JSON.stringify(['proposals', 'pending']))
    expect(calledKeys).toContain(JSON.stringify(['proposals', 'all']))
    expect(calledKeys).toContain(JSON.stringify(['knowledge']))
    expect(calledKeys).toContain(JSON.stringify(['dashboard', 'stats']))
    expect(calledKeys).toContain(JSON.stringify(['dashboard', 'automation-feed']))
  })

  it('[F1003-15] invalidates both decisions and decisions-feed on success', async () => {
    const { Wrapper, queryClient } = makeWrapper()
    const invalidateSpy = vi.spyOn(queryClient, 'invalidateQueries')

    apiFetchMock.mockResolvedValueOnce({ results: [{ id: 'p-1', ok: true }] })

    const { result } = renderHook(() => useConfirmBatchProposals(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ ids: ['p-1'], action: 'accept' })
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    const calledKeys = calledKeysOf(invalidateSpy)
    expect(calledKeys).toContain(JSON.stringify(['decisions']))
    expect(calledKeys).toContain(JSON.stringify(['decisions-feed']))
  })

  it("[F205-17] marks a cached ['tasks', filter] list query invalidated on success", async () => {
    const { Wrapper, queryClient } = makeWrapper()
    queryClient.setQueryData(['tasks', 'active'], [])
    expect(queryClient.getQueryState(['tasks', 'active'])?.isInvalidated).toBe(false)

    apiFetchMock.mockResolvedValueOnce({ results: [{ id: 'p-1', ok: true }] })

    const { result } = renderHook(() => useConfirmBatchProposals(), { wrapper: Wrapper })

    await act(async () => {
      result.current.mutate({ ids: ['p-1'], action: 'accept' })
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    expect(queryClient.getQueryState(['tasks', 'active'])?.isInvalidated).toBe(true)
  })
})

// [F1224-699] Accepting a status suggestion changes what is due and the learning numbers.
describe('proposal confirm hooks and reviews', () => {
  beforeEach(() => apiFetchMock.mockReset())

  const keys = [['reviews'], ['learning', 'stats'], ['dashboard', 'due-reviews']]

  // [F1224-699]
  it('refreshes reviews and learning on success', async () => {
    const hooks = [
      { useHook: useResolveProposal, vars: { id: 'p-1', action: 'accept' } },
      { useHook: useConfirmBatchProposals, vars: { ids: ['p-1'], action: 'accept' } },
    ]
    for (const { useHook, vars } of hooks) {
      const { Wrapper, queryClient } = makeWrapper()
      for (const key of keys) queryClient.setQueryData(key, [])
      apiFetchMock.mockResolvedValueOnce({})

      const { result } = renderHook(() => useHook(), { wrapper: Wrapper })
      await act(async () => {
        result.current.mutate(vars as never)
      })
      await waitFor(() => expect(result.current.isSuccess).toBe(true))

      for (const key of keys) {
        expect([key, queryClient.getQueryState(key)?.isInvalidated]).toEqual([key, true])
      }
    }
  })
})
