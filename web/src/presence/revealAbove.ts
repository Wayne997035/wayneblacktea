/** Space left between what is revealed and the composer or the page header. */
const GAP = 16

// [F1224-742] Scrolls the page so that `el` ends just above the composer, which
// covers the bottom of the window. With `keepTop`, an element taller than the
// room there is starts just below the page header instead. No smooth scrolling.
export function revealAbove(el: Element, composer: Element, keepTop: boolean): void {
  const box = el.getBoundingClientRect()
  const limit = composer.getBoundingClientRect().top - GAP
  const header = parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--spacing-header')) || 0
  const highest = header + GAP
  const tooTall = keepTop && box.height > limit - highest
  window.scrollBy({ top: tooTall ? box.top - highest : box.bottom - limit })
}
