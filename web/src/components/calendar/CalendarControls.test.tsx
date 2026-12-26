import { describe, expect, it } from 'vitest'
import { render } from '@testing-library/react'

import { CalendarControls } from './CalendarControls'

describe('CalendarControls', () => {
  // [F1224-740] the page header is sticky too and would cover a bar at top 0
  // [F1224-772] and on a phone, where it is a third of the screen, it scrolls away
  it('sticks below the page header, but not on a phone', () => {
    const { container } = render(
      <CalendarControls
        selectedDate={new Date(2026, 11, 26)}
        view="month"
        kindFilter={new Set()}
        onDateChange={() => {}}
        onViewChange={() => {}}
        onToggleKind={() => {}}
      />,
    )
    const bar = container.firstElementChild as HTMLElement
    expect(bar.className.split(' ')).toContain('sm:sticky')
    expect(bar.className.split(' ')).not.toContain('sticky')
    expect(bar.style.top).toBe('var(--spacing-header)')
  })
})
