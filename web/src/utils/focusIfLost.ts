// [F1224-754] A control that is disabled while its request runs, or removed by what the
// request did, drops the focus on <body>. Put it somewhere useful then, and only then.
export function focusIfLost(target: () => HTMLElement | null | undefined): void {
  // The next frame, then one task: the query library publishes "no longer pending" from a
  // zero-delay timer, and a button that is still disabled cannot take the focus.
  requestAnimationFrame(() =>
    setTimeout(() => {
      if (document.activeElement === document.body) target()?.focus({ preventScroll: true })
    }),
  )
}

/**
 * The card after this one in DOM order, else the one before it. Call it when the action is
 * sent: afterwards the card may be gone. Cards marked data-leaving are about to go.
 */
export function neighbourCard(list: Element | null | undefined, card: Element | null): HTMLElement | undefined {
  const cards = Array.from(list?.querySelectorAll<HTMLElement>('article') ?? [])
  const at = cards.findIndex((c) => c === card)
  if (at === -1) return undefined
  const stays = (c: HTMLElement) => !c.hasAttribute('data-leaving')
  return cards.slice(at + 1).find(stays) ?? cards.slice(0, at).reverse().find(stays)
}
