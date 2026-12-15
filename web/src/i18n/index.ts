import i18n from 'i18next'
import { initReactI18next } from 'react-i18next'
import zhTW from './zh-TW.json'
import en from './en.json'

const savedLang = localStorage.getItem('wbt-lang') ?? 'zh-TW'

// [F1214-05] Keep <html lang> equal to the interface language so screen
// readers and browser translation use the right one. Registered before init:
// in i18next 27 init calls changeLanguage, which sets resolvedLanguage and then
// emits languageChanged, so this one listener covers page load and every later
// switch (index.test.ts checks both). An unsupported saved value resolves to
// the fallback language.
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
