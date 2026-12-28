import { useCallback, useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, apiFetch } from '../lib/api'
import { useRefreshToday } from './useToday'
import type { ApprovalListResponse, ApprovalView } from '../types/api'

// [F1224-321] Approval cards: GET /api/runtime/actions is the only source of what
// is shown; a decision is sent once and the list is read again whatever happened.

const APPROVALS_KEY = ['runtime', 'actions'] as const

export type DecisionOutcome = { ok: true } | { ok: false; status?: number; code?: string }

export function useApprovals() {
  return useQuery<ApprovalView[]>({
    queryKey: APPROVALS_KEY,
    queryFn: async () => {
      const body = await apiFetch<ApprovalListResponse>('/api/runtime/actions')
      if (!Array.isArray(body?.actions)) throw new Error('unreadable approval list')
      return body.actions
    },
    refetchOnMount: 'always',
  })
}

// react-query only watches visibilitychange. Use once per page.
export function useRefetchApprovalsOnFocus() {
  const queryClient = useQueryClient()
  useEffect(() => {
    const onFocus = () => {
      void queryClient.refetchQueries({ queryKey: APPROVALS_KEY }, { cancelRefetch: false })
    }
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [queryClient])
}

/** Reads the list again; an answer already on its way is too old, so drop it. */
export function useRefreshApprovals() {
  const queryClient = useQueryClient()
  return useCallback(
    () =>
      queryClient
        .cancelQueries({ queryKey: APPROVALS_KEY })
        .then(() => queryClient.invalidateQueries({ queryKey: APPROVALS_KEY })),
    [queryClient],
  )
}

function failure(err: unknown): DecisionOutcome {
  if (!(err instanceof ApiError)) return { ok: false }
  let code: unknown
  try {
    code = (JSON.parse(err.message.slice(err.message.indexOf('{'))) as { error?: unknown }).error
  } catch {
    code = undefined
  }
  return { ok: false, status: err.status, code: typeof code === 'string' ? code : undefined }
}

const actionPath = (id: string, verb: 'approve' | 'reject') =>
  `/api/runtime/actions/${encodeURIComponent(id)}/${verb}`

export function useApprovalDecisions() {
  const queryClient = useQueryClient()
  const refresh = useRefreshApprovals()
  const refreshToday = useRefreshToday()
  // The ref blocks a second click before React has re-rendered; the state draws it.
  const inFlight = useRef(new Set<string>())
  const [sending, setSending] = useState<ReadonlySet<string>>(new Set())

  const approval = useMutation({
    mutationFn: (view: ApprovalView) =>
      apiFetch<ApprovalView>(actionPath(view.id, 'approve'), {
        method: 'POST',
        body: JSON.stringify({ target_hash: view.target_hash }),
      }),
    onSuccess: () => {
      refreshToday()
      for (const queryKey of [['tasks'], ['projects'], ['dashboard'], ['context', 'today']]) {
        void queryClient.invalidateQueries({ queryKey })
      }
    },
    onSettled: () => refresh(),
  })

  const rejection = useMutation({
    mutationFn: (view: ApprovalView) =>
      apiFetch<ApprovalView>(actionPath(view.id, 'reject'), { method: 'POST', body: '{}' }),
    onSettled: () => refresh(),
  })

  const once = async (
    view: ApprovalView,
    run: (view: ApprovalView) => Promise<unknown>,
  ): Promise<DecisionOutcome | null> => {
    if (inFlight.current.has(view.id)) return null
    inFlight.current.add(view.id)
    setSending(new Set(inFlight.current))
    try {
      await run(view)
      return { ok: true }
    } catch (err) {
      return failure(err)
    } finally {
      inFlight.current.delete(view.id)
      setSending(new Set(inFlight.current))
    }
  }

  return {
    sending,
    approve: (view: ApprovalView) => once(view, approval.mutateAsync),
    reject: (view: ApprovalView) => once(view, rejection.mutateAsync),
  }
}

/** A card can be decided while the server says so and its deadline is ahead. */
export function isActionable(view: ApprovalView, now: number): boolean {
  return view.state === 'awaiting' && Date.parse(view.expires_at) > now
}

/** The current time, re-rendering when the next open card reaches its deadline. */
export function useApprovalClock(actions: readonly ApprovalView[] | undefined): number {
  const [tick, setTick] = useState(0)
  const now = Date.now()
  const next = Math.min(...(actions ?? []).filter((a) => isActionable(a, now)).map((a) => Date.parse(a.expires_at)))
  useEffect(() => {
    if (!Number.isFinite(next)) return
    // setTimeout wraps around above 2^31-1 ms.
    const timer = setTimeout(() => setTick((n) => n + 1), Math.min(next - Date.now(), 2_147_483_647))
    return () => clearTimeout(timer)
  }, [next, tick])
  return now
}
