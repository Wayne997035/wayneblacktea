// [F1224-414] The one place that touches localStorage for the conversation
// pointer. Only the session id is kept here, never any conversation text. A
// localStorage that throws counts as empty and never affects the chat.

const KEY = 'wbt.presence.session'
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

function ignoreStorageError<T>(run: () => T, fallback: T): T {
  try {
    return run()
  } catch {
    return fallback
  }
}

/** The stored id, or null. A value that is not a UUID is removed. */
export function readSessionPointer(): string | null {
  return ignoreStorageError(() => {
    const value = localStorage.getItem(KEY)
    if (value === null || UUID.test(value)) return value
    localStorage.removeItem(KEY)
    return null
  }, null)
}

export function writeSessionPointer(id: string): void {
  ignoreStorageError(() => localStorage.setItem(KEY, id), undefined)
}

export function removeSessionPointer(): void {
  ignoreStorageError(() => localStorage.removeItem(KEY), undefined)
}

/** Removes the pointer only while it still holds `id`: another tab may have stored its own. */
export function removeSessionPointerIf(id: string | null): void {
  if (id !== null && readSessionPointer() === id) removeSessionPointer()
}
