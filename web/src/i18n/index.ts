import i18n from 'i18next'
import { initReactI18next } from 'react-i18next'
import zhTW from './zh-TW.json'
import en from './en.json'

const savedLang = localStorage.getItem('wbt-lang') ?? 'zh-TW'

// [F1214-05] Keep <html lang> equal to the interface language so screen
// readers and browser translation use the right one. Registered before init:
// init calls changeLanguage, which emits languageChanged after it has set
// resolvedLanguage (i18next 27 dist/cjs/i18next.js, init -> changeLanguage ->
// emit), so this one listener covers page load and every later switch. An
// unsupported saved value resolves to the fallback language.
i18n.on('languageChanged', (lng: string) => {
  document.documentElement.lang = i18n.resolvedLanguage ?? lng
})

void i18n
  .use(initReactI18next)
  .init({
    resources: {
      'zh-TW': { translation: zhTW },
      en: { translation: en },
    },
    lng: savedLang,
    fallbackLng: 'zh-TW',
    interpolation: {
      escapeValue: false,
    },
  })

export default i18n
