import type { Ref } from 'react'
import { X, Menu } from 'lucide-react'
import { ThemeToggle } from '../ui/ThemeToggle'
import { LanguageToggle } from '../ui/LanguageToggle'
import { useApiPing } from '../../hooks/useApiPing'
import { useTranslation } from 'react-i18next'

interface HeaderProps {
  onMenuClick?: () => void;
  sidebarOpen?: boolean;
  /** [F1224-740] where the focus goes when the menu closes */
  menuButtonRef?: Ref<HTMLButtonElement>;
}

export function Header({ onMenuClick, sidebarOpen = false, menuButtonRef }: HeaderProps) {
  const { t } = useTranslation()
  const { isSuccess, isError } = useApiPing()
  const apiConnected = isSuccess && !isError

  return (
    <header
      className="flex items-center justify-between px-3 sm:px-4 sticky top-0 z-[60] shrink-0"
      style={{
        height: 'var(--spacing-header)',
        background: 'var(--color-bg-card)',
        borderBottom: '1px solid var(--color-border)',
      }}
    >
      <div className="flex items-center gap-2 sm:gap-3 min-w-0">
        {/* Hamburger: visible on mobile + tablet (< lg), hidden on desktop */}
        <button
          ref={menuButtonRef}
          type="button"
          onClick={onMenuClick}
          aria-label={sidebarOpen ? t('nav.closeMenu') : t('nav.openMenu')}
          aria-expanded={sidebarOpen}
          className="lg:hidden flex shrink-0 items-center justify-center w-11 h-11 rounded-md transition-colors"
          style={{ background: 'transparent' }}
          onMouseEnter={(e) => { e.currentTarget.style.background = 'var(--color-bg-hover)' }}
          onMouseLeave={(e) => { e.currentTarget.style.background = 'transparent' }}
        >
          <span
            style={{
              display: 'block',
              transition: 'transform 220ms ease, opacity 220ms ease',
              transform: sidebarOpen ? 'rotate(90deg)' : 'rotate(0deg)',
            }}
          >
            {sidebarOpen
              ? <X size={20} aria-hidden="true" />
              : <Menu size={20} aria-hidden="true" />
            }
          </span>
        </button>

        <a
          href="/"
          className="flex items-center gap-2 rounded outline-none focus-visible:ring-2 min-w-0"
          aria-label={t('nav.home')}
          style={{ textDecoration: 'none' }}
        >
          <img
            src="/icon.png"
            alt=""
            aria-hidden="true"
            width={204}
            height={136}
            className="h-28 w-auto shrink-0 sm:h-36"
            style={{ display: 'block', objectFit: 'contain' }}
          />
          <span
            className="hidden sm:inline font-mono font-medium tracking-widest text-sm"
            style={{ color: 'var(--color-accent-blue)' }}
          >
            CONTROL ROOM
          </span>
        </a>
      </div>

      <div className="flex items-center gap-1 shrink-0">
        <LanguageToggle />
        <ThemeToggle />
        <div
          className="w-2 h-2 rounded-full ml-2"
          style={{ background: apiConnected ? 'var(--color-success)' : 'var(--color-error)' }}
          aria-label={apiConnected ? t('api.connected') : t('api.disconnected')}
          role="img"
          title={apiConnected ? t('api.connected') : t('api.disconnected')}
        />
      </div>
    </header>
  )
}
