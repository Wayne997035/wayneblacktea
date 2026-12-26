import i18n from 'i18next'

// Pure wording helpers for RunCard. Every string that comes from the server is
// returned as plain text; a component renders it in a React text node only.

/** [F1224-571] The wording for a server code, or the code itself when there is none. */
export function worded(prefix: string, code: string): string {
  const key = `${prefix}.${code}`
  return i18n.exists(key) ? i18n.t(key) : code
}

// [F1224-572] Costs are in millionths of a US dollar.
function amountText(microUsd: number): string {
  if (microUsd === 0) return '$0'
  if (microUsd < 100) return '< $0.0001'
  const usd = microUsd / 1_000_000
  return `$${usd.toFixed(microUsd < 1_000_000 ? 4 : 2)}`
}

/** [F1224-572] An incomplete sum is never worded as free or as the exact figure. */
export function costText(microUsd: number, complete: boolean): string {
  if (complete) return amountText(microUsd)
  if (microUsd < 100) return i18n.t('runs.cost.unknown')
  return i18n.t('runs.cost.atLeast', { cost: amountText(microUsd) })
}
