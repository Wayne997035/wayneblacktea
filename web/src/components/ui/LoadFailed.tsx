import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { focusIfLost } from '../../utils/focusIfLost'

interface LoadFailedProps {
  onRetry: () => void;
}

/** The heading nearest to el, looking outwards but never out of a dialog. */
function nearestHeading(el: Element): HTMLElement | null {
  for (let around = el.parentElement; around; around = around.parentElement) {
    const heading = around.querySelector<HTMLElement>('h1, h2, h3')
    if (heading || around.matches('dialog, [role="dialog"]')) return heading
  }
  return null
}

// [F1224-760] A read that failed says so and can be tried again; it is never shown as "nothing there".
export function LoadFailed({ onRetry }: LoadFailedProps) {
  const { t } = useTranslation()
  // [F1224-788] What was asked for takes the place of the button that had the focus.
  const heading = useRef<HTMLElement | null>(null)
  useEffect(
    () => () => {
      const target = heading.current
      if (!target) return
      if (!target.hasAttribute('tabindex')) target.tabIndex = -1
      focusIfLost(() => target)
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
          heading.current = nearestHeading(e.currentTarget)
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
