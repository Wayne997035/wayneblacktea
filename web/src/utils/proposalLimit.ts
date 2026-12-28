// [F1224-755] GET /api/proposals?status=… lists at most the newest rows of each type: the
// same number as perTypeLimit in internal/handler/proposal_handler.go.
// The pending list is read from /api/proposals/pending, which is not cut.
export const PROPOSALS_PER_TYPE = 200

/** True when some type is at the limit, so the list may not be all of it. */
export function reachesTypeLimit(proposals: { type: string }[]): boolean {
  const counts = new Map<string, number>()
  for (const { type } of proposals) counts.set(type, (counts.get(type) ?? 0) + 1)
  return [...counts.values()].some((count) => count >= PROPOSALS_PER_TYPE)
}
