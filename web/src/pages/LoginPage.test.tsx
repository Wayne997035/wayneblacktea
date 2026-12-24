import { afterEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import i18next from 'i18next'
import { LoginPage } from './LoginPage'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

afterEach(async () => {
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

async function submit(fetchImpl: () => Promise<Response>) {
  vi.stubGlobal('fetch', vi.fn(fetchImpl))
  const view = render(<LoginPage />)
  fireEvent.change(screen.getByPlaceholderText(i18next.t('auth.keyPlaceholder')), { target: { value: 'k' } })
  fireEvent.click(screen.getByRole('button', { name: i18next.t('auth.signIn') }))
  return view
}

const status = (code: number) => () => Promise.resolve(new Response('', { status: code }))

describe('LoginPage', () => {
  // [F1224-282]
  it('tells a wrong key from a busy or failing server', async () => {
    for (const [code, message] of [
      [401, en.auth.wrongKey],
      [429, en.auth.tooMany],
      [500, en.auth.serverUnavailable],
    ] as const) {
      const view = await submit(status(code))
      expect(await screen.findByRole('alert')).toHaveTextContent(message)
      view.unmount()
    }
    expect(new Set([en.auth.wrongKey, en.auth.tooMany, en.auth.serverUnavailable]).size).toBe(3)
  })

  // [F1224-282]
  it('reports an unreachable server when the request never gets a response', async () => {
    await submit(() => Promise.reject(new TypeError('Failed to fetch')))
    expect(await screen.findByRole('alert')).toHaveTextContent(en.auth.serverUnavailable)
  })

  // [F1224-282]
  it('translates the sign-in failure', async () => {
    await i18next.changeLanguage('zh-TW')
    await submit(status(401))
    expect(await screen.findByRole('alert')).toHaveTextContent(zhTW.auth.wrongKey)
  })

  // [F1224-288]
  it('shows the sign-in form in the interface language', async () => {
    await i18next.changeLanguage('zh-TW')
    render(<LoginPage />)
    expect(screen.getByPlaceholderText(zhTW.auth.keyPlaceholder)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: zhTW.auth.signIn })).toBeInTheDocument()
  })
})
