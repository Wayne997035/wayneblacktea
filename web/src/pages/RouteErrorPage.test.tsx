// [F1224-334] A page that throws keeps the app usable and says so.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import i18next from 'i18next'
import { routes } from '../routes'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

const broken = vi.hoisted(() => ({ page: false, shell: false }))

vi.mock('./ProposalsPage', () => ({
  ProposalsPage: () => {
    if (broken.page) throw new Error('secret-boom')
    return <h1>proposals ok</h1>
  },
}))

vi.mock('../components/layout/PageShell', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../components/layout/PageShell')>()
  return {
    PageShell: () => {
      if (broken.shell) throw new Error('secret-boom')
      return <actual.PageShell />
    },
  }
})

const logged = vi.fn()

beforeEach(() => {
  broken.page = true
  broken.shell = false
  logged.mockClear()
  vi.spyOn(console, 'error').mockImplementation(logged)
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string) => {
      const body = url.includes('/api/health/llm') ? { status: 'ok' } : []
      return Promise.resolve(new Response(JSON.stringify(body), { status: 200 }))
    }),
  )
})

afterEach(async () => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
  await i18next.changeLanguage('en')
})

function open(path = '/proposals') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={createMemoryRouter(routes, { initialEntries: [path] })} />
    </QueryClientProvider>,
  )
}

// The error page owns the alert that offers a reload.
function errorBlock() {
  const block = screen.getByRole('button', { name: i18next.t('error.reload') }).closest('[role="alert"]')
  if (!block) throw new Error('the reload button is not inside an alert')
  return within(block as HTMLElement)
}

const sidebarLink = (name: string) => screen.queryAllByRole('link', { name })

describe('route error page', () => {
  // [F1224-334]
  it.each([
    ['en', en],
    ['zh-TW', zhTW],
  ])('keeps the side menu and explains the crash in %s', async (lng, text) => {
    await i18next.changeLanguage(lng)
    open()

    expect(errorBlock().getByText(text.error.pageCrashed)).toBeInTheDocument()
    expect(sidebarLink(text.nav.vision).length).toBeGreaterThan(0)
    expect(document.body.textContent).not.toContain('secret-boom')
    expect(document.body.textContent).not.toContain('RouteErrorPage.test')
    expect(logged.mock.calls.flat().some((a) => a instanceof Error && a.message === 'secret-boom')).toBe(true)
  })

  // [F1224-334]
  it('another page works after the crash', async () => {
    const user = userEvent.setup()
    open()
    errorBlock()

    await user.click(sidebarLink(en.nav.vision)[0])

    expect(await screen.findByRole('heading', { level: 1, name: en.vision.title })).toBeInTheDocument()
    expect(screen.queryByText(en.error.pageCrashed)).toBeNull()
  })

  // [F1224-334]
  it('the root error page catches a crash of the shell itself', () => {
    broken.page = false
    broken.shell = true
    open()

    expect(errorBlock().getByText(en.error.pageCrashed)).toBeInTheDocument()
    expect(sidebarLink(en.nav.vision)).toHaveLength(0)
    expect(document.body.textContent).not.toContain('secret-boom')
  })

  // [F1224-334]
  it('offers a reload and a way home', async () => {
    const reload = vi.fn()
    vi.stubGlobal('location', { ...window.location, reload })
    const user = userEvent.setup()
    open()

    expect(errorBlock().getByRole('link', { name: en.error.backHome })).toHaveAttribute('href', '/')
    await user.click(errorBlock().getByRole('button', { name: en.error.reload }))

    await waitFor(() => expect(reload).toHaveBeenCalledTimes(1))
  })
})
