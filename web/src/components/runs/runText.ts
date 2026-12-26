import i18n from 'i18next'

// Pure wording helpers for RunCard. Every string that comes from the server is
// returned as plain text; a component renders it in a React text node only.

/** [F1224-571] The wording for a server code, or the code itself when there is none. */
export function worded(prefix: string, code: string): string {
  const key = `${prefix}.${code}`
  return i18n.exists(key) ? i18n.t(key) : code
}

/** [F1224-572] A cost in millionths of a US dollar. */
export function costText(microUsd: number): string {
  return `$${(microUsd / 1_000_000).toFixed(4)}`
}
