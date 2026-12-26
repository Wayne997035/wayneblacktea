import i18n from 'i18next'

/**
 * [F1224-163] The one source of the locale used to format dates and relative
 * times: the interface language, never the browser's.
 *
 * Reads the shared i18next instance; importing ../i18n here would initialise
 * it a second time.
 */
export function uiLocale(): string {
  return i18n.resolvedLanguage ?? 'zh-TW'
}
