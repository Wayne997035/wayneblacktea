import { useMutation, useQueryClient } from '@tanstack/react-query'
import i18n from 'i18next'
import { apiFetch } from '../lib/api'
import { useToastStore } from '../stores/toastStore'
import { ALREADY_RESOLVED_KEY, confirmFailureKey } from '../utils/batchFailure'
import type { PendingProposal } from '../types/api'
import { invalidateDecisionLists } from './useDecisions'

interface ResolveVars {
  id: string
  action: 'accept' | 'reject'
}

interface ResolveResponse {
  proposal: PendingProposal
  concept?: unknown
}

export function useResolveProposal() {
  const qc = useQueryClient()
  return useMutation<ResolveResponse, Error, ResolveVars>({
    mutationFn: ({ id, action }) =>
      apiFetch<ResolveResponse>(`/api/proposals/${id}/confirm`, {
        method: 'POST',
        body: JSON.stringify({ action }),
      }),
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['proposals', 'pending'] })
      void qc.invalidateQueries({ queryKey: ['proposals', 'all'] })
      void qc.invalidateQueries({ queryKey: ['knowledge'] })
      void qc.invalidateQueries({ queryKey: ['dashboard', 'stats'] })
      void qc.invalidateQueries({ queryKey: ['dashboard', 'automation-feed'] })
      // goal/project proposals now create rows server-side (766916a, 198b814);
      // follow the existing useGoals/useProjects mutation convention so the
      // UI reflects the new record instead of waiting for a manual refresh.
      void qc.invalidateQueries({ queryKey: ['goals'] })
      void qc.invalidateQueries({ queryKey: ['projects'] })
      void qc.invalidateQueries({ queryKey: ['context', 'today'] })
      // [F205-16] accepting a task-type proposal creates a task row server-side; ['tasks'] prefix-matches useAllTasks' ['tasks', statusFilter] key.
      void qc.invalidateQueries({ queryKey: ['tasks'] })
      // [F1003-15] accepting a decision-type proposal creates a Decision row
      // server-side — keep both decision list caches in sync too.
      invalidateDecisionLists(qc)
      // [F1224-699] accepting a status suggestion takes a concept out of the due
      // list; the dashboard card keeps its own copy of that list.
      void qc.invalidateQueries({ queryKey: ['reviews'] })
      void qc.invalidateQueries({ queryKey: ['learning'] })
      void qc.invalidateQueries({ queryKey: ['dashboard', 'due-reviews'] })
    },
    onError: (error: Error) => {
      // Error state is surfaced via mutation.isError in the calling component.
      // Log here for observability without crashing the UI.
      console.error('useResolveProposal: resolve failed', error)
      // [F1224-709] Handled in another tab, or expired: the card is out of date and
      // goes with the next read, so the reason is said where it stays readable.
      if (confirmFailureKey(error) === ALREADY_RESOLVED_KEY) {
        useToastStore.getState().addToast({
          type: 'info',
          message: i18n.t('knowledge.proposals.notProcessed', { reason: i18n.t(ALREADY_RESOLVED_KEY) }),
        })
        void qc.invalidateQueries({ queryKey: ['proposals', 'pending'] })
        void qc.invalidateQueries({ queryKey: ['proposals', 'all'] })
      }
    },
  })
}
