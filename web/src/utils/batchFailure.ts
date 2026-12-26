// [F1224-642] The batch endpoint reports each failed row in the backend's English.
// Only these exact strings have their own wording; everything else is "other".
// Sources: internal/handler/proposal_handler.go and gtd_handler.go.
const REASONS = new Map([
  ['project name already exists', 'projectNameTaken'],
  ['goal not found', 'goalMissing'],
  ['not found or already resolved', 'alreadyResolved'],
])

/** i18n key of the reason a batch row failed. */
export function batchFailureKey(error: string | undefined): string {
  return `knowledge.proposals.batchFailure.${REASONS.get(error ?? '') ?? 'other'}`
}
