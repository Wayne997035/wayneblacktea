// [F1224-162] The vision page is fully translated.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, act } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18next from 'i18next'
import { VisionPage } from './VisionPage'

const item = {
  id: 'v1',
  title: '整理工作流程',
  why_blocked: '還沒有時間處理',
  depends_on: [],
  parent_initiative: '第二季改善',
  status: 'open',
  created_at: '2026-03-05T12:00:00Z',
}

let listFails = false

beforeEach(async () => {
  listFails = false
  vi.stubGlobal(
    'fetch',
    vi.fn((_url: string, init?: RequestInit) => {
      // The create request never answers, so the submitting state stays up.
      if (init?.method === 'POST') return new Promise(() => {})
      if (listFails) return Promise.resolve(new Response('boom', { status: 500 }))
      return Promise.resolve(new Response(JSON.stringify([item]), { status: 200 }))
    }),
  )
  await i18next.changeLanguage('zh-TW')
})

afterEach(async () => {
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <VisionPage />
    </QueryClientProvider>,
  )
}

/** Visible text, aria-labels and placeholders must hold no English word. */
function expectNoEnglish() {
  const strings = [document.body.textContent ?? '']
  for (const el of document.body.querySelectorAll('[aria-label], [placeholder]')) {
    strings.push(el.getAttribute('aria-label') ?? '', el.getAttribute('placeholder') ?? '')
  }
  expect(strings.filter((s) => /[A-Za-z]{2,}/.test(s))).toEqual([])
}

describe('VisionPage', () => {
  // [F1224-162]
  it('renders fully translated', async () => {
    const user = userEvent.setup()
    renderPage()
    await screen.findByText('整理工作流程')
    expect(screen.getByRole('heading', { name: '願景' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: '開放中' })).toBeInTheDocument()
    expectNoEnglish()

    await user.click(screen.getByRole('button', { name: '建立新的願景項目' }))
    await user.click(screen.getByRole('button', { name: '建立' }))
    expect(screen.getAllByRole('alert')).toHaveLength(2)
    expectNoEnglish()

    await user.type(screen.getByLabelText(/標題/), '新的方向')
    await user.type(screen.getByLabelText(/卡住原因/), '等待決定')
    await user.click(screen.getByRole('button', { name: '建立' }))
    expect(await screen.findByRole('button', { name: '建立中…' })).toBeDisabled()
    expectNoEnglish()
  })

  // [F1224-162]
  it('renders fully translated when the list fails to load', async () => {
    listFails = true
    renderPage()
    expect(await screen.findByRole('alert')).toHaveTextContent('願景項目載入失敗')
    expectNoEnglish()
  })

  // [F1224-163]
  it('switching language re-renders dates', async () => {
    renderPage()
    expect(await screen.findByText('3月5日')).toBeInTheDocument()

    await act(async () => {
      await i18next.changeLanguage('en')
    })
    expect(screen.getByText('Mar 5')).toBeInTheDocument()
  })
})
