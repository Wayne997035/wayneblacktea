import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { TodayMeta, TodayPanel } from './TodayPanel'
import en from '../i18n/en.json'
import zhTW from '../i18n/zh-TW.json'

const AT = '2026-12-24T06:00:00Z'

function block(items: unknown[], extra: Record<string, unknown> = {}) {
  return { items, total: items.length, truncated: false, ...extra }
}

function task(id: string, title: string, stale = false) {
  return { id, title, assignee: 'claude', updated_at: AT, stale }
}

function setupItem(id: string) {
  // The server sends an English title; it differs from every locale string so the
  // test can tell which of the two reached the screen.
  return { kind: 'setup', id, title: `server title of ${id}`, stale: false }
}

function payload(overrides: Record<string, unknown> = {}) {
  return {
    generated_at: AT,
    timezone: 'Asia/Taipei',
    day: '2026-12-24',
    version: { version: 'v9.8.7', commit: 'abc', build_date: 'd' },
    doing: block([task('d1', 'Build the panel'), task('d2', 'Old work', true)], { total: 2 }),
    waiting: block([
      setupItem('conversation_unconfigured'),
      setupItem('llm_down'),
      setupItem('discord_degraded'),
      { kind: 'task', id: 't1', title: 'Pick a layout', updated_at: AT, stale: false },
      { kind: 'proposal', id: 'p1', title: 'Add a goal', proposal_type: 'goal', updated_at: AT, stale: true },
    ]),
    done_today: block([{ id: 'x1', title: 'Login spec', assignee: 'claude', completed_at: AT }]),
    ...overrides,
  }
}

let response: () => Promise<Response>
const json = (body: unknown) => () => Promise.resolve(new Response(JSON.stringify(body), { status: 200 }))

function renderPanel() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <TodayMeta />
        <TodayPanel />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const region = (name: string) => screen.getByRole('region', { name: new RegExp(`^${name}`) })

beforeEach(() => {
  response = json(payload())
  vi.stubGlobal(
    'fetch',
    vi.fn(() => response()),
  )
})

afterEach(async () => {
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

describe('TodayPanel', () => {
  // [F1224-775] jsdom applies no media query, so the classes that decide it are read.
  it('is one line with the counts on a phone, and unfolds', async () => {
    response = json(payload({ waiting: block([setupItem('llm_down')], { total: 76, truncated: true }) }))
    renderPanel()
    const line = await screen.findByRole('button', {
      name: `${en.today.doing} 2 · ${en.today.waiting} 76+ · ${en.today.doneToday} 1`,
    })
    const blocks = document.getElementById(line.getAttribute('aria-controls') ?? '')
    expect(line).toHaveClass('min-[801px]:hidden', 'min-h-11')
    expect(line).toHaveAttribute('aria-expanded', 'false')
    expect(blocks).toHaveClass('hidden', 'min-[801px]:grid')

    fireEvent.click(line)
    expect(line).toHaveAttribute('aria-expanded', 'true')
    expect(blocks).not.toHaveClass('hidden')
  })

  // [F1224-781]
  it('says on that line that the read failed', async () => {
    response = () => Promise.resolve(new Response('{}', { status: 500 }))
    renderPanel()
    expect(
      await screen.findByRole('button', {
        name: `${en.today.doing} · ${en.today.waiting} · ${en.today.doneToday} — ${en.today.unavailable}`,
      }),
    ).toBeInTheDocument()
  })

  // [F1224-285]
  it('renders the three blocks with totals and stale marks', async () => {
    renderPanel()
    expect(await screen.findByText('Build the panel')).toBeInTheDocument()

    expect(screen.getAllByRole('heading').map((h) => h.textContent)).toEqual([
      `${en.today.doing} 2`,
      `${en.today.waiting} 5`,
      `${en.today.doneToday} 1`,
    ])
    expect(within(region(en.today.doing)).getByText(en.today.stale)).toBeInTheDocument()
    expect(within(region(en.today.waiting)).getByText(en.today.stale)).toBeInTheDocument()

    expect(screen.getByRole('link', { name: 'Build the panel' })).toHaveAttribute('href', '/gtd')
    expect(screen.getByRole('link', { name: 'Pick a layout' })).toHaveAttribute('href', '/gtd')
    expect(screen.getByRole('link', { name: 'Login spec' })).toHaveAttribute('href', '/gtd')
    expect(screen.getByRole('link', { name: 'Add a goal' })).toHaveAttribute('href', '/proposals')
    // [F1224-749]
    for (const link of screen.getAllByRole('link')) expect(link).toHaveClass('inline-flex', 'items-center', 'min-h-11')

    for (const id of ['conversation_unconfigured', 'llm_down', 'discord_degraded'] as const) {
      const text = screen.getByText(en.today.setup[id])
      expect(text.closest('a')).toBeNull()
      expect(screen.queryByText(`server title of ${id}`)).toBeNull()
    }

    expect(screen.getByText(/v9\.8\.7/)).toHaveTextContent(
      new Intl.DateTimeFormat('en', { timeStyle: 'short' }).format(new Date(AT)),
    )
  })

  // [F1224-285]
  it('shows five items, then all of them, and counts the rest', async () => {
    const six = Array.from({ length: 6 }, (_, i) => task(`d${i}`, `item ${i}`))
    response = json(payload({ doing: block(six), done_today: block(six.slice(0, 2), { total: 9 }) }))
    renderPanel()
    await screen.findByText('item 0', { selector: 'section:first-of-type a' })

    const doing = within(region(en.today.doing))
    expect(doing.getAllByRole('link')).toHaveLength(5)
    expect(doing.getByText(en.today.more.replace('{{count}}', '1'))).toBeInTheDocument()

    fireEvent.click(doing.getByRole('button', { name: en.today.expandLabel.replace('{{block}}', en.today.doing) }))
    expect(doing.getAllByRole('link')).toHaveLength(6)
    expect(doing.queryByText(/more$/)).toBeNull()

    // total above what the server sent: the rest stays counted, with nothing to expand
    const done = within(region(en.today.doneToday))
    expect(done.getByText(en.today.more.replace('{{count}}', '7'))).toBeInTheDocument()
    expect(done.queryByRole('button')).toBeNull()
  })

  // [F1224-288]
  it('shows a truncated total as a lower bound', async () => {
    const items = Array.from({ length: 5 }, (_, i) => task(`d${i}`, `item ${i}`))
    response = json(payload({ doing: block(items, { total: 500, truncated: true }) }))
    renderPanel()
    expect(await screen.findByRole('heading', { name: new RegExp(`^${en.today.doing}\\s*500\\+$`) })).toBeInTheDocument()
    expect(screen.getByText(en.today.moreAtLeast.replace('{{count}}', '495'))).toBeInTheDocument()
  })

  // [F1224-285]
  it('shows one block as unavailable and leaves the other two', async () => {
    response = json(payload({ waiting: block([], { error: 'unavailable' }) }))
    renderPanel()
    expect(await screen.findByText('Build the panel')).toBeInTheDocument()
    const waiting = within(region(en.today.waiting))
    expect(waiting.getByText(en.today.unavailable)).toBeInTheDocument()
    expect(waiting.queryByText(en.today.empty)).toBeNull()
    expect(screen.getByText('Login spec')).toBeInTheDocument()
    expect(screen.getAllByText(en.today.unavailable)).toHaveLength(1)
  })

  // [F1224-285]
  it('shows three empty blocks', async () => {
    response = json(payload({ doing: block([]), waiting: block([]), done_today: block([]) }))
    renderPanel()
    expect(await screen.findAllByText(en.today.empty)).toHaveLength(3)
    expect(screen.queryByText(en.today.unavailable)).toBeNull()
  })

  // [F1224-285]
  it('shows three unavailable blocks when the request fails', async () => {
    response = () => Promise.resolve(new Response('boom', { status: 500 }))
    renderPanel()
    expect(await screen.findAllByText(en.today.unavailable)).toHaveLength(3)
    expect(screen.queryByText(en.today.empty)).toBeNull()
  })

  // [F1224-285]
  it('shows loading, not empty, while the request is pending', () => {
    response = () => new Promise<Response>(() => {})
    renderPanel()
    expect(screen.getAllByText(en.common.loading)).toHaveLength(3)
    expect(screen.queryByText(en.today.empty)).toBeNull()
  })

  // [F1224-650]
  it('names the two providers chat can use when it is off', () => {
    for (const locale of [en, zhTW]) {
      expect(locale.today.setup.conversation_unconfigured).toContain('Claude')
      expect(locale.today.setup.conversation_unconfigured).toContain('Groq')
    }
  })

  // [F1224-285]
  it('translates the blocks', async () => {
    await i18next.changeLanguage('zh-TW')
    renderPanel()
    expect(await screen.findByText(zhTW.today.setup.llm_down)).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: new RegExp(`^${zhTW.today.doing}\\s*2$`) })).toBeInTheDocument()
    expect(screen.getByText(zhTW.today.setup.conversation_unconfigured)).toBeInTheDocument()
    expect(screen.getByText(zhTW.today.setup.discord_degraded)).toBeInTheDocument()
    expect(screen.getAllByText(zhTW.today.stale)).toHaveLength(2)
  })
})
