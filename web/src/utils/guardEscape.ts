/**
 * [F1224-769] Asks before Escape closes a dialog that holds typed work, every time.
 * `cancel` alone is not enough: a second Escape in a row closes the dialog even when
 * the first `cancel` was prevented, so the key is stopped as well. An Escape that only
 * ends an input-method composition is not a request to close.
 *
 * Returns the function that takes the listeners off again.
 */
export function guardEscape(dialog: HTMLDialogElement, isDirty: () => boolean, confirmClose: () => boolean): () => void {
  const onEscape = (e: Event) => {
    if (e instanceof KeyboardEvent && (e.key !== 'Escape' || e.isComposing)) return
    if (!isDirty()) return
    e.preventDefault()
    if (confirmClose()) dialog.close()
  }
  dialog.addEventListener('keydown', onEscape)
  dialog.addEventListener('cancel', onEscape)
  return () => {
    dialog.removeEventListener('keydown', onEscape)
    dialog.removeEventListener('cancel', onEscape)
  }
}
