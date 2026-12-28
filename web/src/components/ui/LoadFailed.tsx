import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { focusIfLost } from '../../utils/focusIfLost'

interface LoadFailedProps {
  onRetry: () => void;
}

const REGION = 'section, main, dialog, [role="dialog"]'

/**
 * Where the focus may go from el, best first: the title of the region around it, that
 * region, then the same further out. The elements in between are no use: a card is
 * another element once it has its rows. [F1224-792]
 */
function placesAround(el: Element): HTMLElement[] {
  const places: HTMLElement[] = []
  let region = el.closest<HTMLElement>(REGION)
  while (region) {
    const headings = Array.from(region.querySelectorAll<HTMLElement>('h1, h2, h3'))
    const title = headings.find((h) => h.closest(REGION) === region)
    if (title) places.push(title)
    places.push(region)
    region = region.parentElement?.closest<HTMLElement>(REGION) ?? null
  }
  return places
}

// [F1224-760] A read that failed says so and can be tried again; it is never shown as "nothing there".
export function LoadFailed({ onRetry }: LoadFailedProps) {
  const { t } = useTranslation()
  // [F1224-788] What was asked for takes the place of the button that had the focus.
  const places = useRef<HTMLElement[]>([])
  useEffect(
    () => () => {
      const around = places.current
      focusIfLost(() => {
        const place = around.find((el) => el.isConnected)
        if (place && !place.hasAttribute('tabindex')) place.tabIndex = -1
        return place
      })
    },
    [],
  )
  return (
    <div
      role="alert"
      className="rounded-md p-3 text-body-sm flex items-center justify-between gap-3"
      style={{
        background: 'var(--color-error-bg)',
        border: '1px solid var(--color-error)',
        color: 'var(--color-error)',
      }}
    >
      <span>{t('error.loadFailed')}</span>
      {/* [F1224-764] 44 px tall at every width */}
      <button
        type="button"
        onClick={(e) => {
          places.current = placesAround(e.currentTarget)
          onRetry()
        }}
        className="min-h-11 shrink-0 rounded-md px-4 text-body-sm transition-opacity hover:opacity-80"
        style={{
          background: 'transparent',
          border: '1px solid var(--color-error)',
          color: 'var(--color-error)',
          cursor: 'pointer',
        }}
      >
        {t('common.retry')}
      </button>
    </div>
  )
}
