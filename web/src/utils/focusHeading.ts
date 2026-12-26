// [F1224-644] After a delete the focused button leaves the page, so focus moves to
// the section heading. One frame later: after a closing dialog has handed focus
// back to its opener. Pages without that heading are left as they are.
export function focusHeading(id: string): void {
  requestAnimationFrame(() => document.getElementById(id)?.focus())
}
