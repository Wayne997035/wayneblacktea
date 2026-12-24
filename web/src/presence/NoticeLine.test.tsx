import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import i18next from 'i18next'
import { NoticeLine } from './NoticeLine'
import type { TodayNotice } from '../types/api'

let todayReads: { status: number; notice?: unknown }[] = []
let todayCount = 0
let client: QueryClient

/** Answers reads of today in order; the last answer repeats. */
function fakeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const method = init?.method ?? 'GET'
  const path = String(input)
  if (method === 'GET' && path === '/api/today') {
    const read = todayReads[Math.min(todayCount, todayReads.length - 1)]
    todayCount++
    const body = read.status === 200 ? JSON.stringify({ notice: read.notice }) : 'boom'
    return Promise.resolve(new Response(body, { status: read.status }))
  }
  return Promise.reject(new Error(`unexpected ${method} ${path}`))
}

function renderLine() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <NoticeLine />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const serve = (notice: unknown) => {
  todayReads = [{ status: 200, notice }]
}
const region = () => screen.findByRole('region', { name: i18next.t('notice.region') })

beforeEach(() => {
  todayReads = []
  todayCount = 0
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
})

afterEach(async () => {
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

const due = (when: string, count: number): TodayNotice => ({
  key: `due:7f0c2a52-8a53-4f0e-9d0e-0d6a3f6f3f11:2026-12-24`,
  kind: 'due',
  when,
  title: 'Renew domain',
  count,
})

interface Case {
  name: string
  notice: TodayNotice
  en: string
  zh: string
  to: string | null
}

const CASES: Case[] = [
  {
    name: 'due overdue',
    notice: due('overdue', 0),
    en: '“Renew domain” is overdue',
    zh: '「Renew domain」已逾期',
    to: '/gtd',
  },
  {
    name: 'due today with others',
    notice: due('today', 2),
    en: '“Renew domain” is due today (and 2 more)',
    zh: '「Renew domain」今天到期（另有 2 件）',
    to: '/gtd',
  },
  {
    name: 'due tomorrow',
    notice: due('tomorrow', 0),
    en: '“Renew domain” is due tomorrow',
    zh: '「Renew domain」明天到期',
    to: '/gtd',
  },
  {
    name: 'known setup',
    notice: { key: 'setup:llm_down:2026-12-24', kind: 'setup', ref: 'llm_down', title: 'server text', count: 0 },
    en: 'Every AI provider keeps failing',
    zh: '所有 AI 供應商持續失敗',
    to: null,
  },
  {
    name: 'unknown setup',
    notice: { key: 'setup:new_thing:2026-12-24', kind: 'setup', ref: 'new_thing', title: 'Do the new thing', count: 0 },
    en: 'Do the new thing',
    zh: 'Do the new thing',
    to: null,
  },
  {
    name: 'job failed',
    notice: {
      key: 'job_failed:daily-notion-briefing:2026-12-24',
      kind: 'job_failed',
      ref: 'daily-notion-briefing',
      count: 0,
    },
    en: 'The Notion morning briefing failed in the last 24 hours',
    zh: 'Notion 早報在過去 24 小時內執行失敗',
    to: null,
  },
  {
    name: 'proposals waiting',
    notice: { key: 'proposals_waiting:2026-52', kind: 'proposals_waiting', count: 6 },
    en: '6 proposals have been waiting for you for more than 3 days',
    zh: '有 6 件提案等你超過 3 天',
    to: '/proposals',
  },
  {
    name: 'tasks stale',
    notice: { key: 'tasks_stale:2026-52', kind: 'tasks_stale', count: 4 },
    en: '4 tasks assigned to you have not moved for more than 7 days',
    zh: '有 4 件指派給你的任務超過 7 天沒動',
    to: '/gtd',
  },
]

async function expectSentence(notice: TodayNotice, sentence: string, to: string | null) {
  serve(notice)
  const view = renderLine()
  const line = await region()
  expect(line.querySelector('p')?.textContent).toBe(sentence)
  const link = within(line).queryByRole('link')
  if (to === null) {
    expect(link).toBeNull()
  } else {
    expect(link).toHaveAttribute('href', to)
    // the whole sentence, the count included, is the link
    expect(link?.textContent).toBe(sentence)
  }
  view.unmount()
  todayCount = 0
}

describe('NoticeLine wording', () => {
  // [F1224-485]
  it('words every kind in both languages', async () => {
    for (const lng of ['en', 'zh-TW'] as const) {
      await i18next.changeLanguage(lng)
      for (const c of CASES) {
        await expectSentence(c.notice, lng === 'en' ? c.en : c.zh, c.to)
      }
    }
    await i18next.changeLanguage('en')
    await expectSentence(
      { key: 'proposals_waiting:2026-52', kind: 'proposals_waiting', count: 1 },
      '1 proposal has been waiting for you for more than 3 days',
      '/proposals',
    )
    await expectSentence(
      { key: 'tasks_stale:2026-52', kind: 'tasks_stale', count: 1 },
      '1 task assigned to you has not moved for more than 7 days',
      '/gtd',
    )
    await expectSentence(
      { key: 'job_failed:nightly-x:2026-12-24', kind: 'job_failed', ref: 'nightly-x', count: 0 },
      'nightly-x failed in the last 24 hours',
      null,
    )
  })

  // [F1224-485]
  it('renders title as text', async () => {
    const title = '<img src=x onerror=alert(1)> $t(today.doing) {{count}}'
    serve({ ...due('today', 0), title })
    renderLine()
    const line = await region()
    expect(line.querySelector('p')?.textContent).toBe(`“${title}” is due today`)
    expect(document.querySelector('img')).toBeNull()
  })
})
