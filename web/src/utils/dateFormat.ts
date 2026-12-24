import i18n from 'i18next'
import { uiLocale } from './locale'

// [F1224-163]
export function formatDueDate(due: string): string {
  const date = new Date(due)
  const now = new Date()

  const todayStart = new Date(now.getFullYear(), now.getMonth(), now.getDate())
  const dateStart = new Date(date.getFullYear(), date.getMonth(), date.getDate())

  const diff = dateStart.getTime() - todayStart.getTime()

  if (diff === 0) return i18n.t('common.today')
  if (diff === 86_400_000) return i18n.t('common.tomorrow')
  return date.toLocaleDateString(uiLocale(), { month: 'short', day: 'numeric' })
}
