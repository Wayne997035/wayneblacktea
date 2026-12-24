import { Moon, Sun } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useThemeStore } from '../../stores/themeStore'

export function ThemeToggle() {
  const { t } = useTranslation()
  const { theme, toggle } = useThemeStore()
  const isDark = theme === 'dark'

  return (
    <button
      type="button"
      onClick={toggle}
      aria-label={t('common.themeToggle')}
      aria-pressed={isDark}
      className="flex items-center justify-center w-11 h-11 rounded-md transition-colors"
      style={{ color: isDark ? 'var(--color-text-muted)' : 'var(--color-warning)' }}
      onMouseEnter={(e) => { e.currentTarget.style.background = 'var(--color-bg-hover)' }}
      onMouseLeave={(e) => { e.currentTarget.style.background = 'transparent' }}
    >
      {isDark ? <Moon size={18} aria-hidden="true" /> : <Sun size={18} aria-hidden="true" />}
    </button>
  )
}
