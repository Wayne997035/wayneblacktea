import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { apiFetch } from '../lib/api'
import type { DeleteResponse, Goal, GoalStatus } from '../types/api'

export function useGoals() {
  return useQuery<Goal[]>({
    queryKey: ['goals'],
    queryFn: () => apiFetch<Goal[]>('/api/goals'),
    // Defence: backend may return JSON null for an empty list; never let a null reach .length.
    select: (data) => data ?? [],
  })
}

export interface CreateGoalRequest {
  title: string;
  area?: string;
  description?: string;
  due_date?: string | null;
}

export function useCreateGoal() {
  const queryClient = useQueryClient()
  return useMutation<Goal, Error, CreateGoalRequest>({
    mutationFn: (data) =>
      apiFetch<Goal>('/api/goals', {
        method: 'POST',
        body: JSON.stringify(data),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['goals'] })
      void queryClient.invalidateQueries({ queryKey: ['context', 'today'] })
    },
  })
}

export interface UpdateGoalRequest {
  title?: string;
  area?: string | null;
  description?: string | null;
  status?: GoalStatus;
  due_date?: string | null;
}

export function useUpdateGoal() {
  const queryClient = useQueryClient()
  return useMutation<Goal, Error, { id: string } & UpdateGoalRequest>({
    mutationFn: ({ id, ...body }) =>
      apiFetch<Goal>(`/api/goals/${id}`, {
        method: 'PATCH',
        body: JSON.stringify(body),
      }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: ['goals'] })
      void queryClient.invalidateQueries({ queryKey: ['context', 'today'] })
    },
  })
}

// [F1224-166] onSettled, not onSuccess: a 404 means the row is already gone, so
// the lists must be refetched then too.
export function useDeleteGoal() {
  const queryClient = useQueryClient()
  return useMutation<DeleteResponse, Error, string>({
    mutationFn: (id) => apiFetch<DeleteResponse>(`/api/goals/${id}`, { method: 'DELETE' }),
    onSettled: () => {
      void queryClient.invalidateQueries({ queryKey: ['goals'] })
      void queryClient.invalidateQueries({ queryKey: ['context', 'today'] })
      void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
    },
  })
}
