// [F1224-570] The page is reachable from the real menu through the real routes.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import i18next from 'i18next'
import { routes } from '../routes'

beforeEach(() => {
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string) => {
      let body: unknown = []
      if (url.includes('/api/health/llm')) body = { status: 'ok' }
      else if (url.startsWith('/api/runtime/runs')) body = { runs: [] }
      else if (url === '/api/dashboard/ai-cost') body = { total_cost_usd: 0, by_model: [] }
      return Promise.resolve(new Response(JSON.stringify(body), { status: 200 }))
    }),
  )
})

afterEach(async () => {
  cleanup()
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

describe('runs route', () => {
  // [F1224-570]
  it('is the last menu item and opens the page', async () => {
    const cases = [
      { lng: 'zh-TW', item: '執行紀錄', title: '執行紀錄與花費', menu: '主要導覽' },
      { lng: 'en', item: 'Run history', title: 'Run history and cost', menu: 'Main navigation' },
    ]
    for (const c of cases) {
      cleanup()
      await i18next.changeLanguage(c.lng)
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
      render(
        <QueryClientProvider client={client}>
          <RouterProvider router={createMemoryRouter(routes, { initialEntries: ['/runs'] })} />
        </QueryClientProvider>,
      )

      expect(await screen.findByRole('heading', { level: 1, name: c.title })).toBeInTheDocument()
      // Desktop, tablet rail and drawer each carry the menu.
      const menus = screen.getAllByRole('navigation', { name: c.menu })
      expect(menus).toHaveLength(3)
      for (const menu of menus) {
        const links = within(menu).getAllByRole('link')
        const last = links[links.length - 1]
        // The icon rail hides the label and shows it in a tooltip.
        expect(last.textContent).toBe(c.item)
        expect(last).toHaveAttribute('href', '/runs')
        expect(last).toHaveAttribute('aria-current', 'page')
        expect(links[links.length - 2]).toHaveAttribute('href', '/presence')
      }
    }
  })
})
