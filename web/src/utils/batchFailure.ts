// [F1224-642] A failed confirm reports the backend's English.
// Only these exact strings have their own wording; the raw text is never shown.
// Sources: internal/handler/proposal_handler.go and gtd_handler.go.
import { ApiError } from '../lib/api'

const REASONS = new Map([
  ['project name already exists', 'projectNameTaken'],
  ['goal not found', 'goalMissing'],
  ['not found or already resolved', 'alreadyResolved'],
  // [F1224-699]
  ['concept no longer exists', 'conceptMissing'],
  ['concept status already changed', 'conceptChanged'],
  // Only a single confirm sends these three.
  ['proposal already resolved', 'alreadyResolved'],
  ['proposal not found or already resolved', 'alreadyResolved'],
  ['proposal not found', 'alreadyResolved'],
])

const key = (reason: string) => `knowledge.proposals.batchFailure.${reason}`

/** [F1224-709] The proposal was handled elsewhere, or is gone: its card is out of date. */
export const ALREADY_RESOLVED_KEY = key('alreadyResolved')

/** i18n key of the reason a batch row failed. */
export function batchFailureKey(error: string | undefined): string {
  return key(REASONS.get(error ?? '') ?? 'other')
}

/** [F1224-699] i18n key of the reason a single confirm failed, if it is a known one. */
export function confirmFailureKey(err: unknown): string | undefined {
  if (!(err instanceof ApiError)) return undefined
  let error: unknown
  try {
    error = (JSON.parse(err.message.slice(err.message.indexOf('{'))) as { error?: unknown } | null)?.error
  } catch {
    return undefined
  }
  const reason = typeof error === 'string' ? REASONS.get(error) : undefined
  return reason === undefined ? undefined : key(reason)
}
