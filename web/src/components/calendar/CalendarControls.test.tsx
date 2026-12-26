import { describe, expect, it } from 'vitest'
import { render } from '@testing-library/react'

import { CalendarControls } from './CalendarControls'

describe('CalendarControls', () => {
  // [F1224-740] the page header is sticky too and would cover a bar at top 0
  it('sticks below the page header', () => {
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
    expect(bar.className.split(' ')).toContain('sticky')
    expect(bar.style.top).toBe('var(--spacing-header)')
  })
})
