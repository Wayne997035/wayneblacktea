import { useState, useEffect, useRef } from 'react'
import { Outlet } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { Sidebar } from './Sidebar'
import { Header } from './Header'
import { GlobalSearch } from '../GlobalSearch/GlobalSearch'
import { useUiStore } from '../../stores/uiStore'
import { LLMHealthBanner } from './LLMHealthBanner'

/** Returns true when the active element is an editable field (input, textarea, contentEditable). */
function isEditableTarget(el: Element | null): boolean {
  if (!el) return false
  const tag = el.tagName
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return true
  if ((el as HTMLElement).isContentEditable) return true
  return false
}

/** A side rail stays below the header while the page scrolls past it. */
const railStyle = {
  top: 'var(--spacing-header)',
  height: 'calc(100dvh - var(--spacing-header))',
}

export function PageShell() {
  const { t } = useTranslation()
  const [sidebarOpen, setSidebarOpen] = useState(false)
  const { searchOpen, closeSearch, toggleSearch } = useUiStore()

  const drawerRef = useRef<HTMLDivElement>(null)
  const menuButtonRef = useRef<HTMLButtonElement>(null)
  const wasOpen = useRef(false)

  // [F1224-740] Opening takes the focus into the menu; closing hands it back, unless
  // the user has put it somewhere else meanwhile.
  useEffect(() => {
    if (sidebarOpen) {
      drawerRef.current?.querySelector('a')?.focus({ preventScroll: true })
    } else if (wasOpen.current) {
      const active = document.activeElement
      if (active === document.body || drawerRef.current?.contains(active)) {
        menuButtonRef.current?.focus({ preventScroll: true })
      }
    }
    wasOpen.current = sidebarOpen
  }, [sidebarOpen])

  // [F1224-740] From this width the drawer and its button are hidden, and an open
  // menu would leave the page inert with nothing to close it.
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return
    const wide = window.matchMedia('(min-width: 1024px)')
    const onChange = (e: MediaQueryListEvent) => {
      if (e.matches) setSidebarOpen(false)
    }
    wide.addEventListener('change', onChange)
    return () => wide.removeEventListener('change', onChange)
  }, [])

  // Lock body scroll when overlay is open
  useEffect(() => {
    document.body.style.overflow = (sidebarOpen || searchOpen) ? 'hidden' : ''
    return () => { document.body.style.overflow = '' }
  }, [sidebarOpen, searchOpen])

  // Escape closes sidebar (search palette handles its own Escape with stopPropagation)
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') setSidebarOpen(false) }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [])

  // ⌘K / Ctrl+K opens search palette — MUST skip when user is typing in an input
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'k' || !(e.metaKey || e.ctrlKey)) return
      // Skip if the active element is an editable field
      if (isEditableTarget(document.activeElement)) return
      e.preventDefault()
      e.stopPropagation()
      toggleSearch()
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [toggleSearch])

  return (
    <div className="flex flex-col" style={{ minHeight: '100vh', background: 'var(--color-bg-base)' }}>
      <Header
        onMenuClick={() => setSidebarOpen((v) => !v)}
        sidebarOpen={sidebarOpen}
        menuButtonRef={menuButtonRef}
      />

      <GlobalSearch isOpen={searchOpen} onClose={closeSearch} />

      {/* [F1224-740] The document is what scrolls. An overflow or a fixed height here
          would stop every `sticky` below from sticking. */}
      <div className="flex flex-1">
        {/* Desktop: always-visible 240px sidebar */}
        <div className="hidden lg:block shrink-0 sticky self-start overflow-y-auto" style={{ width: '240px', ...railStyle }}>
          <Sidebar />
        </div>

        {/* Tablet: collapsed 56px icon rail */}
        <div className="hidden sm:block lg:hidden shrink-0 sticky self-start overflow-y-auto" style={{ width: '56px', ...railStyle }}>
          <Sidebar collapsed />
        </div>

        {/* Overlay backdrop starts below the sticky header */}
        <div
          className="fixed inset-x-0 bottom-0 z-40 lg:hidden"
          aria-hidden="true"
          style={{
            top: 'var(--spacing-header)',
            background: 'var(--color-overlay-55)', // [F0925-25]
            opacity: sidebarOpen ? 1 : 0,
            pointerEvents: sidebarOpen ? 'auto' : 'none',
            transition: 'opacity 250ms ease',
          }}
          onClick={() => setSidebarOpen(false)}
        />

        {/* Slide-in sidebar — always mounted for smooth animation */}
        <div
          ref={drawerRef}
          inert={!sidebarOpen}
          className="fixed left-0 bottom-0 z-50 lg:hidden"
          role="dialog"
          aria-modal="true"
          aria-label={t('nav.drawer')}
          style={{
            top: 'var(--spacing-header)',
            width: '240px',
            transform: sidebarOpen ? 'translateX(0)' : 'translateX(-240px)',
            transition: 'transform 280ms cubic-bezier(0.4, 0, 0.2, 1)',
            willChange: 'transform',
          }}
        >
          <Sidebar onNavigate={() => setSidebarOpen(false)} />
        </div>

        <main
          inert={sidebarOpen}
          // [F1224-740] nothing here scrolls sideways; a select is as wide as its
          // longest option unless told otherwise
          className="flex-1 min-w-0 [&_select]:max-w-full"
          style={{ background: 'var(--color-bg-base)' }}
        >
          {/* [F1203-59] */}
          <LLMHealthBanner />
          <Outlet />
        </main>
      </div>
    </div>
  )
}
