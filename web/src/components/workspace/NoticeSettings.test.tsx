import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { NoticeSettings } from './NoticeSettings'
import en from '../../i18n/en.json'

const copy = en.notice.settings

let mutes: unknown = []
let listStatus = 200
let writeStatus = 204
let calls: string[] = []

const mute = (key: string) => ({ key, created_at: '2026-12-24T04:00:00Z' })
const keys = () => (mutes as ReturnType<typeof mute>[]).map((m) => m.key)

function fakeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const method = init?.method ?? 'GET'
  const path = String(input)
  calls.push(init?.body ? `${method} ${path} ${String(init.body)}` : `${method} ${path}`)
  if (method === 'GET' && path === '/api/attention/mutes') {
    const body = listStatus === 200 ? JSON.stringify({ mutes }) : 'boom'
    return Promise.resolve(new Response(body, { status: listStatus }))
  }
  const reply = () => Promise.resolve(new Response(writeStatus === 204 ? null : 'boom', { status: writeStatus }))
  if (method === 'POST' && path === '/api/attention/mutes') {
    const { key } = JSON.parse(String(init?.body)) as { key: string }
    if (writeStatus === 204) mutes = [mute(key), ...(mutes as unknown[])]
    return reply()
  }
  if (method === 'DELETE' && path.startsWith('/api/attention/mutes/')) {
    const key = decodeURIComponent(path.slice('/api/attention/mutes/'.length))
    if (writeStatus === 204) mutes = (mutes as ReturnType<typeof mute>[]).filter((m) => m.key !== key)
    return reply()
  }
  return Promise.reject(new Error(`unexpected ${method} ${path}`))
}

function renderSettings() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <NoticeSettings />
    </QueryClientProvider>,
  )
}

const toggle = () => screen.findByRole('checkbox', { name: copy.enabled })
const writes = () => calls.filter((c) => !c.startsWith('GET'))
const reopenName = (kind: string) => copy.reopenLabel.replace('{{kind}}', kind)

beforeEach(() => {
  mutes = []
  listStatus = 200
  writeStatus = 204
  calls = []
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
})

afterEach(() => {
  vi.unstubAllGlobals()
})

describe('NoticeSettings', () => {
  // [F1224-488]
  it('shows the switch and the closed kinds', async () => {
    mutes = [mute('kind:due'), mute('setup:llm_down'), mute('kind:unheard_of')]
    const view = renderSettings()
    expect(await toggle()).toBeChecked()
    expect(screen.getAllByRole('listitem')).toHaveLength(1)
    expect(screen.getByRole('button', { name: reopenName(en.notice.kind.due) })).toBeInTheDocument()
    expect(screen.queryByText(en.notice.kind.setup)).toBeNull()
    view.unmount()

    mutes = [mute('all'), mute('kind:tasks_stale'), mute('kind:setup')]
    renderSettings()
    expect(await toggle()).not.toBeChecked()
    // listed with the switch off too, in the fixed order of kinds
    expect(screen.getAllByRole('listitem').map((li) => li.querySelector('span')?.textContent)).toEqual([
      en.notice.kind.setup,
      en.notice.kind.tasks_stale,
    ])
  })

  // [F1224-488]
  it('turns everything off and on', async () => {
    renderSettings()
    fireEvent.click(await toggle())
    await waitFor(async () => expect(await toggle()).not.toBeChecked())
    await waitFor(async () => expect(await toggle()).toBeEnabled())
    fireEvent.click(await toggle())
    await waitFor(async () => expect(await toggle()).toBeChecked())
    expect(writes()).toEqual([
      'POST /api/attention/mutes {"key":"all","mode":"forever"}',
      'DELETE /api/attention/mutes/all',
    ])
  })

  // [F1224-488]
  it('reopens one kind', async () => {
    mutes = [mute('kind:due')]
    renderSettings()
    fireEvent.click(await screen.findByRole('button', { name: reopenName(en.notice.kind.due) }))
    expect(await screen.findByText(copy.noneClosed)).toBeInTheDocument()
    expect(screen.queryByRole('listitem')).toBeNull()
    expect(writes()).toEqual(['DELETE /api/attention/mutes/kind%3Adue'])
  })

  // [F1224-488]
  it('reports a failure and keeps the state', async () => {
    writeStatus = 500
    renderSettings()
    fireEvent.click(await toggle())
    expect(await screen.findByRole('alert')).toHaveTextContent(copy.actionFailed)
    expect(keys()).toEqual([])
    expect(await toggle()).toBeChecked()
  })

  // [F1224-488]
  it('says when it cannot read', async () => {
    for (const [status, list] of [
      [500, []],
      [200, null],
    ] as const) {
      listStatus = status
      mutes = list
      const view = renderSettings()
      expect(await screen.findByText(copy.unavailable)).toBeInTheDocument()
      expect(screen.queryByRole('checkbox')).toBeNull()
      expect(screen.queryByText(copy.noneClosed)).toBeNull()
      view.unmount()
    }
  })
})
