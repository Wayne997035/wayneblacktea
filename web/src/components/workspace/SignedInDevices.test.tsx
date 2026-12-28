import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18next from 'i18next'
import { SignedInDevices } from './SignedInDevices'
import { useAuthStore } from '../../stores/authStore'
import en from '../../i18n/en.json'
import zhTW from '../../i18n/zh-TW.json'

const CHROME =
  'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0 Safari/537.36'
const UNKNOWN = 'some-client/' + 'y'.repeat(100)

function device(id: string, userAgent: string, current: boolean) {
  return {
    id,
    user_agent: userAgent,
    created_at: '2026-12-01T04:00:00Z',
    last_seen_at: '2026-12-20T04:00:00Z',
    expires_at: '2027-01-19T04:00:00Z',
    current,
  }
}

let devices: ReturnType<typeof device>[] = []
let listStatus = 200
let revokeStatus = 204
let calls: string[] = []
let client: QueryClient

function fakeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const method = init?.method ?? 'GET'
  const path = String(input)
  calls.push(`${method} ${path}`)
  if (method === 'GET' && path === '/api/sessions') {
    const body = listStatus === 200 ? JSON.stringify(devices) : 'boom'
    return Promise.resolve(new Response(body, { status: listStatus }))
  }
  if (method === 'DELETE' && path === '/api/session') {
    return Promise.resolve(new Response(null, { status: 204 }))
  }
  if (method === 'DELETE' && path.startsWith('/api/sessions/')) {
    // 404 means another tab already removed the row, so it is gone either way.
    if (revokeStatus === 204 || revokeStatus === 404) {
      devices = devices.filter((d) => path !== `/api/sessions/${d.id}`)
    }
    return Promise.resolve(new Response(revokeStatus === 204 ? null : 'err', { status: revokeStatus }))
  }
  return Promise.reject(new Error(`unexpected ${method} ${path}`))
}

function renderDevices() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <SignedInDevices />
    </QueryClientProvider>,
  )
}

const revokeName = (name: string) => en.devices.revokeLabel.replace('{{device}}', name)
const revokeButton = () => screen.findByRole('button', { name: revokeName(UNKNOWN.slice(0, 60)) })
const lists = () => calls.filter((c) => c === 'GET /api/sessions').length
const deletes = () => calls.filter((c) => c.startsWith('DELETE'))

beforeEach(() => {
  devices = [device('a', CHROME, true), device('b', UNKNOWN, false)]
  listStatus = 200
  revokeStatus = 204
  calls = []
  useAuthStore.setState({ status: 'authenticated' })
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
  vi.spyOn(window, 'confirm').mockReturnValue(true)
})

afterEach(async () => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

describe('SignedInDevices', () => {
  // [F1224-283]
  it('revokes another device and refetches', async () => {
    renderDevices()
    const button = await revokeButton()
    expect(screen.getByText('Chrome / macOS')).toBeInTheDocument()
    expect(screen.getByText(en.devices.current)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: revokeName('Chrome / macOS') })).toBeNull()

    fireEvent.click(button)
    await waitFor(() => expect(screen.queryByText(UNKNOWN.slice(0, 60))).toBeNull())
    expect(window.confirm).toHaveBeenCalledTimes(1)
    expect(deletes()).toEqual(['DELETE /api/sessions/b'])
    expect(lists()).toBe(2)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  // [F1224-283]
  it('sends nothing when the confirmation is cancelled', async () => {
    vi.mocked(window.confirm).mockReturnValue(false)
    renderDevices()
    fireEvent.click(await revokeButton())
    await new Promise((r) => setTimeout(r, 30))
    expect(deletes()).toEqual([])
  })

  // [F1224-283]
  it('refetches quietly when the device is already gone', async () => {
    revokeStatus = 404
    renderDevices()
    fireEvent.click(await revokeButton())
    await waitFor(() => expect(lists()).toBe(2))
    await waitFor(() => expect(screen.queryByText(UNKNOWN.slice(0, 60))).toBeNull())
    expect(screen.queryByRole('alert')).toBeNull()
  })

  // [F1224-283]
  it('reports a revoke the server refused', async () => {
    revokeStatus = 500
    renderDevices()
    fireEvent.click(await revokeButton())
    expect(await screen.findByRole('alert')).toHaveTextContent(en.devices.actionFailed)
    expect(screen.getByText(UNKNOWN.slice(0, 60))).toBeInTheDocument()
  })

  // [F1224-283]
  it('signs this device out', async () => {
    renderDevices()
    fireEvent.click(await screen.findByRole('button', { name: en.devices.signOutHere }))
    await waitFor(() => expect(useAuthStore.getState().status).toBe('unauthenticated'))
    expect(deletes()).toEqual(['DELETE /api/session'])
  })

  // [F1224-288]
  it('drops cached data when this device signs out', async () => {
    renderDevices()
    client.setQueryData(['presence', 'today'], { day: '2026-12-24' })
    fireEvent.click(await screen.findByRole('button', { name: en.devices.signOutHere }))
    await waitFor(() => expect(useAuthStore.getState().status).toBe('unauthenticated'))
    expect(client.getQueryData(['presence', 'today'])).toBeUndefined()
  })

  // [F1224-283]
  it('says the list is unavailable instead of empty', async () => {
    listStatus = 500
    renderDevices()
    expect(await screen.findByText(en.devices.unavailable)).toBeInTheDocument()
    expect(screen.queryByText(en.devices.empty)).toBeNull()
  })

  // [F1224-283]
  it('translates the list and formats dates in the interface language', async () => {
    await i18next.changeLanguage('zh-TW')
    renderDevices()
    expect(await screen.findByText(zhTW.devices.current)).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: zhTW.devices.title })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: zhTW.devices.signOutHere })).toBeInTheDocument()
    const date = new Intl.DateTimeFormat('zh-TW', { dateStyle: 'medium' }).format(new Date('2027-01-19T04:00:00Z'))
    expect(screen.getAllByText(zhTW.devices.expires.replace('{{date}}', date))).toHaveLength(2)
  })
})
