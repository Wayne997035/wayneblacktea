import i18n from 'i18next'
import { uiLocale } from './locale'
import { taipeiDay } from './dueDate'

interface DueDateOptions {
  /** Say "Today" / "Tomorrow" instead of the date for those two days. */
  relative?: boolean
  year?: boolean
}

// [F1224-163] [F1224-342] The one format for task due dates. A date without a
// time is stored as UTC midnight, and the Taipei day of that instant is the UTC
// day, so the Taipei day is right for both kinds. The browser's zone is never
// used. An unreadable date gives ''.
export function formatDueDate(due: string, { relative = true, year = false }: DueDateOptions = {}): string {
  const ms = Date.parse(due)
  if (Number.isNaN(ms)) return ''
  const day = taipeiDay(new Date(ms))

  if (relative) {
    const diff = Date.parse(day) - Date.parse(taipeiDay())
    if (diff === 0) return i18n.t('common.today')
    if (diff === 86_400_000) return i18n.t('common.tomorrow')
  }

  // `day` parses as UTC midnight, so it is formatted in UTC.
  return new Date(day).toLocaleDateString(uiLocale(), {
    year: year ? 'numeric' : undefined,
    month: 'short',
    day: 'numeric',
    timeZone: 'UTC',
  })
}
