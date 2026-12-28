import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter, Route, Routes } from 'react-router-dom'

import { PageShell } from './PageShell'

// The real Header and Sidebar: what is checked here is the frame around a page.
vi.mock('../../lib/api', async (original) => ({
  ...(await original<typeof import('../../lib/api')>()),
  apiFetch: vi.fn(() => new Promise(() => {})),
}))

/** Tells the page that the window crossed the wide breakpoint. */
let widen: (matches: boolean) => void

beforeEach(() => {
  widen = () => {}
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: false,
    media: query,
    addEventListener: (_type: string, listener: (e: { matches: boolean }) => void) => {
      if (query === '(min-width: 1024px)') widen = (matches) => listener({ matches })
    },
    removeEventListener: () => {},
  }))
})

afterEach(() => {
  vi.unstubAllGlobals()
})

function renderShell() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const { container } = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/x']}>
        <Routes>
          <Route element={<PageShell />}>
            <Route path="/x" element={<input aria-label="page field" />} />
          </Route>
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return {
    drawer: container.querySelector<HTMLElement>('[role="dialog"]')!,
    main: container.querySelector('main')!,
  }
}

const menuButton = () => screen.getByRole('button', { name: /navigation menu/ })
const escape = () => fireEvent.keyDown(document, { key: 'Escape' })

describe('PageShell frame', () => {
  // [F1224-740] a scrolling or fixed-height ancestor is what stops `sticky` from working
  it('nothing between a page and the document scrolls', () => {
    renderShell()
    let node: HTMLElement | null = screen.getByRole('textbox', { name: 'page field' }).parentElement
    let walked = 0
    while (node && node !== document.body) {
      expect(node.className).not.toMatch(/(^|[\s:])overflow-/)
      expect([node.style.height, node.style.overflow, node.style.overflowX, node.style.overflowY]).toEqual(['', '', '', ''])
      node = node.parentElement
      walked++
    }
    expect(walked).toBeGreaterThanOrEqual(3)
  })

  // [F1224-740] `main` no longer scrolls sideways, so a select sized by its longest
  // option (a long project name) would widen the whole document on a phone
  it('keeps a select inside the page', () => {
    const { main } = renderShell()
    expect(main.className.split(' ')).toContain('[&_select]:max-w-full')
  })

  // [F1224-740] [F1224-749]
  it('the closed menu is out of reach and gives the focus back', () => {
    const { drawer, main } = renderShell()
    expect(menuButton().className.split(' ')).toEqual(expect.arrayContaining(['h-11', 'w-11']))
    expect(drawer).toHaveAttribute('inert')
    expect(main).not.toHaveAttribute('inert')

    fireEvent.click(menuButton())
    expect(drawer).not.toHaveAttribute('inert')
    expect(main).toHaveAttribute('inert')
    expect(document.activeElement).toBe(drawer.querySelector('a'))

    escape()
    expect(drawer).toHaveAttribute('inert')
    expect(document.activeElement).toBe(menuButton())

    // moved elsewhere in the meantime: the focus stays there
    fireEvent.click(menuButton())
    const field = screen.getByRole('textbox', { name: 'page field' })
    field.focus()
    escape()
    expect(document.activeElement).toBe(field)

    // wide enough that drawer and button are gone: the menu closes itself
    fireEvent.click(menuButton())
    act(() => widen(false))
    expect(main).toHaveAttribute('inert')
    act(() => widen(true))
    expect(main).not.toHaveAttribute('inert')
    expect(drawer).toHaveAttribute('inert')
  })
})
