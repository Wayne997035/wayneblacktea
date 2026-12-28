import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import { buildControlUrl, useControlChannel, type ServerFrame, type WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { ApiError, apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const KEY = 'wbt.presence.session'
const STORED = '11111111-2222-4333-8444-555555555555'

/** Runs the fake clock forward and lets the pending promises settle. */
const tick = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))

type Body = { client_id: string; resume_id?: string; last_seq?: number }
/** Bodies of the session POSTs, in order. */
const posts = (): Body[] =>
  vi
    .mocked(apiFetch)
    .mock.calls.filter(([path]) => path === '/api/presence/sessions')
    .map(([, init]) => JSON.parse(String(init?.body)) as Body)
const checks = () => vi.mocked(apiFetch).mock.calls.filter(([path]) => path === '/api/sessions').length
const lastSocket = () => FakeWebSocket.instances[FakeWebSocket.instances.length - 1]

async function mount(onFrame: (f: ServerFrame) => void = () => {}) {
  const hook = renderHook(() => useControlChannel({ onFrame, webSocketCtor: ctor }))
  await tick()
  return hook
}

beforeEach(() => {
  localStorage.clear()
  FakeWebSocket.reset()
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockResolvedValue({ id: 'sess-1' })
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('useControlChannel', () => {
  // [F1209-33]
  it('applies seq 1,2,3 and drops duplicate or stale seq', async () => {
    const frames: ServerFrame[] = []
    renderHook(() => useControlChannel({ onFrame: (f) => frames.push(f), webSocketCtor: ctor }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const ws = FakeWebSocket.instances[0]
    act(() => ws.open())
    for (const seq of [1, 2, 2, 1, 3]) {
      act(() => ws.emit({ type: 'presence.state', seq, payload: { state: 'READY' } }))
    }
    // unknown type is dropped even with a fresh seq
    act(() => ws.emit({ type: 'mystery', seq: 4, payload: {} }))
    expect(frames.map((f) => f.seq)).toEqual([1, 2, 3])
  })

  // [F1224-410]
  it('reconnects by close reason', async () => {
    vi.useFakeTimers()
    for (const reason of ['session expired', '', 'session check failed']) {
      FakeWebSocket.reset()
      vi.mocked(apiFetch).mockClear()
      localStorage.setItem(KEY, STORED)
      vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: true })
      const { result, unmount } = await mount()
      act(() => lastSocket().open())
      // far past 24 hours of an open line: the close is still retried
      await tick(25 * 60 * 60 * 1000)
      act(() => lastSocket().serverClose(1006, reason))
      expect(result.current.status).toBe('reconnecting')
      await tick(999)
      expect(posts()).toHaveLength(1)
      await tick(1)
      expect(posts()).toHaveLength(2)
      expect(posts()[1].resume_id).toBe(STORED)
      expect(FakeWebSocket.instances).toHaveLength(2)
      expect(checks()).toBe(0)
      unmount()
    }
    for (const [reason, asked] of [
      ['session revoked', 1],
      ['unsupported', 0],
    ] as const) {
      FakeWebSocket.reset()
      vi.mocked(apiFetch).mockClear()
      const { result, unmount } = await mount()
      act(() => lastSocket().open())
      act(() => lastSocket().serverClose(1008, reason))
      expect(result.current.status).toBe('degraded')
      expect(result.current.send('hi')).toBe(false)
      await tick(60_000)
      expect(posts()).toHaveLength(1)
      expect(FakeWebSocket.instances).toHaveLength(1)
      expect(checks()).toBe(asked)
      unmount()
    }
  })

  // [F1224-411]
  it('backs off then degrades', async () => {
    vi.useFakeTimers()
    localStorage.setItem(KEY, STORED)
    vi.mocked(apiFetch).mockRejectedValue(new ApiError(503, '503'))
    const first = await mount()
    expect(first.result.current.status).toBe('reconnecting')
    let count = 1
    for (const delay of [1000, 2000, 4000, 8000, 16000]) {
      await tick(delay - 1)
      expect(posts()).toHaveLength(count)
      await tick(1)
      expect(posts()).toHaveLength(++count)
    }
    expect(first.result.current.status).toBe('lost')
    await tick(120_000)
    expect(posts()).toHaveLength(6)
    first.unmount()

    // a socket that closes before it opens is a failed attempt too
    FakeWebSocket.reset()
    vi.mocked(apiFetch).mockReset()
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: true })
    const second = await mount()
    for (const delay of [1000, 2000, 4000, 8000, 16000]) {
      act(() => lastSocket().serverClose())
      await tick(delay)
    }
    expect(second.result.current.status).toBe('reconnecting')
    act(() => lastSocket().serverClose())
    expect(second.result.current.status).toBe('lost')
    await tick(120_000)
    expect(FakeWebSocket.instances).toHaveLength(6)
    second.unmount()

    // unmounting while waiting opens nothing more
    FakeWebSocket.reset()
    const third = await mount()
    act(() => lastSocket().serverClose())
    third.unmount()
    await tick(120_000)
    expect(FakeWebSocket.instances).toHaveLength(1)

    // a 401 stops at once
    FakeWebSocket.reset()
    vi.mocked(apiFetch).mockReset()
    vi.mocked(apiFetch).mockRejectedValue(new ApiError(401, '401'))
    const fourth = await mount()
    expect(fourth.result.current.status).toBe('degraded')
    await tick(120_000)
    expect(posts()).toHaveLength(1)
  })

  // [F1224-411]
  it('resets the attempts only after a stable connection', async () => {
    vi.useFakeTimers()
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: true })
    const { result } = await mount()
    // closed 1 ms short of stable, over and over: the waits keep growing
    for (const delay of [1000, 2000, 4000]) {
      act(() => lastSocket().open())
      await tick(9999)
      act(() => lastSocket().serverClose())
      const count = posts().length
      await tick(delay - 1)
      expect(posts()).toHaveLength(count)
      await tick(1)
      expect(posts()).toHaveLength(count + 1)
    }
    // held for 10 s: the next wait is 1 s again
    act(() => lastSocket().open())
    await tick(10_000)
    act(() => lastSocket().serverClose())
    const count = posts().length
    await tick(1000)
    expect(posts()).toHaveLength(count + 1)
    expect(result.current.status).toBe('reconnecting')
  })

  // [F1224-412]
  it('falls back after 409s', async () => {
    vi.useFakeTimers()
    localStorage.setItem(KEY, STORED)
    const busy = new ApiError(409, '409')
    vi.mocked(apiFetch).mockRejectedValue(busy)
    const { result, unmount } = await mount()
    for (let count = 1; count < 8; count++) {
      expect(result.current.status).toBe('reconnecting')
      await tick(999)
      expect(posts()).toHaveLength(count)
      await tick(1)
      expect(posts()).toHaveLength(count + 1)
    }
    expect(posts().map((b) => b.resume_id)).toEqual(Array(8).fill(STORED))
    // the ninth asks for a new conversation; it fails, and only then does the backoff start
    vi.mocked(apiFetch).mockRejectedValue(new ApiError(503, '503'))
    await tick(1000)
    expect(posts()).toHaveLength(9)
    expect(posts()[8]).not.toHaveProperty('resume_id')
    expect(posts()[8]).not.toHaveProperty('last_seq')
    // another tab still uses the stored conversation
    expect(localStorage.getItem(KEY)).toBe(STORED)
    let count = 9
    for (const delay of [1000, 2000, 4000, 8000, 16000]) {
      await tick(delay - 1)
      expect(posts()).toHaveLength(count)
      await tick(1)
      expect(posts()).toHaveLength(++count)
    }
    expect(result.current.status).toBe('lost')
    expect(posts().slice(8).some((b) => 'resume_id' in b)).toBe(false)
    unmount()
  })

  const OTHER = '99999999-2222-4333-8444-555555555555'
  const emit = (type: string, seq: number, payload: Record<string, unknown> = {}) =>
    act(() => lastSocket().emit({ type, seq, payload }))
  /** Holds the line until it counts as stable, drops it and runs to the retry. */
  async function dropAndRetry() {
    await tick(10_000)
    act(() => lastSocket().serverClose())
    await tick(1000)
    act(() => lastSocket().open())
  }

  // [F1224-413]
  it('stores id only after an accepted run', async () => {
    vi.useFakeTimers()
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED })
    await mount()
    act(() => lastSocket().open())
    emit('presence.state', 1, { state: 'READY' })
    emit('runtime.step', 2, { turn: 1 })
    emit('runtime.result', 3, { status: 'rejected', error_code: 'busy' })
    expect(localStorage.getItem(KEY)).toBeNull()
    await dropAndRetry()
    expect(posts()[1]).not.toHaveProperty('resume_id')
    expect(posts()[1]).not.toHaveProperty('last_seq')
    emit('runtime.result', 4, { status: 'completed' })
    expect(localStorage.getItem(KEY)).toBe(STORED)
  })

  // [F1224-790]
  it('stores the id as soon as a run starts', async () => {
    vi.useFakeTimers()
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED })
    await mount()
    act(() => lastSocket().open())
    emit('presence.state', 1, { state: 'READY' })
    expect(localStorage.getItem(KEY)).toBeNull()
    emit('presence.state', 2, { state: 'REASONING' })
    expect(localStorage.getItem(KEY)).toBe(STORED)
  })

  // [F1224-413]
  it('keeps the stored id across failed first attempts', async () => {
    vi.useFakeTimers()
    localStorage.setItem(KEY, STORED)
    vi.mocked(apiFetch).mockRejectedValueOnce(new ApiError(503, '503'))
    await mount()
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: true })
    await tick(1000)
    expect(posts().map((b) => b.resume_id)).toEqual([STORED, STORED])
    // the socket never opening does not drop it either
    act(() => lastSocket().serverClose())
    await tick(2000)
    expect(posts()[2].resume_id).toBe(STORED)
    expect(posts()[2].last_seq).toBe(0)
  })

  // [F1224-413]
  it('reconnects with its own id', async () => {
    vi.useFakeTimers()
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED })
    await mount()
    act(() => lastSocket().open())
    emit('runtime.result', 7, { status: 'failed' })
    localStorage.setItem(KEY, OTHER)
    await dropAndRetry()
    const [first, second] = posts()
    expect(second.resume_id).toBe(STORED)
    expect(second.last_seq).toBe(7)
    expect(second.client_id).toBe(first.client_id)
    expect(first.client_id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    expect(lastSocket().url).toContain(`/sessions/${STORED}/control?client_id=${first.client_id}`)
  })

  // [F1224-413]
  it('resets seq on a new session', async () => {
    vi.useFakeTimers()
    localStorage.setItem(KEY, STORED)
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: true })
    const frames: ServerFrame[] = []
    const { result } = await mount((f) => frames.push(f))
    act(() => lastSocket().open())
    emit('presence.state', 5)
    // the same session resumed: its sequence goes on
    await dropAndRetry()
    emit('presence.state', 5)
    emit('presence.state', 6)
    expect(frames.map((f) => f.seq)).toEqual([5, 6])
    // another session starts again from 1
    vi.mocked(apiFetch).mockResolvedValue({ id: OTHER, resumed: false })
    await dropAndRetry()
    emit('presence.state', 1)
    expect(frames.map((f) => f.seq)).toEqual([5, 6, 1])
    act(() => {
      expect(result.current.send('hi')).toBe(true)
    })
    // the id that could not be resumed is forgotten
    await dropAndRetry()
    expect(posts()[posts().length - 1]).not.toHaveProperty('resume_id')
  })

  // [F1224-284]
  it('checks the session once after an unexpected close', async () => {
    const open = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const ws = FakeWebSocket.instances[0]
    act(() => ws.open())
    vi.mocked(apiFetch).mockRejectedValueOnce(new Error('503: down'))
    act(() => {
      ws.onerror?.()
      ws.serverClose(1008, 'session revoked')
    })
    expect(checks()).toBe(1)
    expect(open.result.current.status).toBe('degraded')
    open.unmount()

    FakeWebSocket.reset()
    vi.mocked(apiFetch).mockClear()
    const closed = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const second = FakeWebSocket.instances[0]
    act(() => second.open())
    closed.unmount()
    second.serverClose(1008, 'session revoked')
    expect(checks()).toBe(0)
  })

  // [F1209-33]
  it('derives ws/wss url from page protocol and session id', () => {
    expect(buildControlUrl('', 'https://app.example.com', 'https:', 'abc')).toBe(
      'wss://app.example.com/api/presence/sessions/abc/control',
    )
    expect(buildControlUrl('', 'http://localhost:5173', 'http:', 'abc')).toBe(
      'ws://localhost:5173/api/presence/sessions/abc/control',
    )
    expect(buildControlUrl('https://api.example.com', 'https://app.example.com', 'https:', 'x1')).toBe(
      'wss://api.example.com/api/presence/sessions/x1/control',
    )
    expect(buildControlUrl('https://api.example.com', 'http://localhost:5173', 'http:', 'x1')).toBe(
      'ws://api.example.com/api/presence/sessions/x1/control',
    )
  })

  // [F1209-33]
  it('goes degraded when session creation fails and never opens a socket', async () => {
    for (const err of [new Error('429: too many'), new Error('500: boom'), new TypeError('network')]) {
      FakeWebSocket.reset()
      vi.mocked(apiFetch).mockRejectedValueOnce(err)
      const { result, unmount } = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
      await waitFor(() => expect(result.current.status).toBe('lost'))
      expect(FakeWebSocket.instances).toHaveLength(0)
      unmount()
    }
  })

  // [F1209-33]
  it('does not open a socket when unmounted before session creation resolves', async () => {
    let resolve!: (v: { id: string }) => void
    vi.mocked(apiFetch).mockReturnValueOnce(new Promise((r) => (resolve = r)))
    const { unmount } = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
    unmount()
    resolve({ id: 'late' })
    await new Promise((r) => setTimeout(r, 30))
    expect(FakeWebSocket.instances).toHaveLength(0)
  })

  // [F1209-33]
  it('closes the socket on unmount without going degraded', async () => {
    const { result, unmount } = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const ws = FakeWebSocket.instances[0]
    act(() => ws.open())
    unmount()
    expect(ws.closed).toBe(true)
    ws.serverClose()
    expect(result.current.status).toBe('open')
  })

  // [F1209-33]
  it('sends user.text without a seq', async () => {
    const { result } = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const ws = FakeWebSocket.instances[0]
    act(() => ws.open())
    act(() => {
      expect(result.current.send('hello')).toBe(true)
    })
    expect(JSON.parse(ws.sent[0])).toEqual({ type: 'user.text', payload: { text: 'hello' } })
  })

  // [F1224-361] [F1224-362]
  it('sends answer.retry and answer.select, and neither once the channel is closed', async () => {
    const { result } = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const ws = FakeWebSocket.instances[0]
    expect(result.current.retry('t1')).toBe(false)
    act(() => ws.open())
    act(() => {
      expect(result.current.retry('t1')).toBe(true)
      expect(result.current.select('t1', 1)).toBe(true)
    })
    expect(ws.sent.map((s) => JSON.parse(s))).toEqual([
      { type: 'answer.retry', payload: { turn_id: 't1' } },
      { type: 'answer.select', payload: { turn_id: 't1', version: 1 } },
    ])
    act(() => ws.serverClose(1008, 'session revoked'))
    expect(result.current.retry('t1')).toBe(false)
    expect(result.current.select('t1', 2)).toBe(false)
    expect(ws.sent).toHaveLength(2)
  })

  /** The four things that may bring a line back. */
  const signals = {
    online: () => act(() => void window.dispatchEvent(new Event('online'))),
    focus: () => act(() => void window.dispatchEvent(new Event('focus'))),
    visible: () => act(() => void document.dispatchEvent(new Event('visibilitychange'))),
    reconnect: (channel: { current: { reconnect: () => void } }) => act(() => channel.current.reconnect()),
  }
  const names = ['online', 'focus', 'visible', 'reconnect'] as const
  const fireAll = async (channel: { current: { reconnect: () => void } }) => {
    for (const name of names) signals[name](channel)
    await tick()
  }
  const counts = () => [posts().length, FakeWebSocket.instances.length]
  const BACKOFF = [1000, 2000, 4000, 8000, 16000]

  /** A new tab on a stored conversation whose line has opened once, at seq 7. */
  async function connected() {
    FakeWebSocket.reset()
    localStorage.setItem(KEY, STORED)
    vi.mocked(apiFetch).mockReset()
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: true })
    const hook = await mount()
    act(() => lastSocket().open())
    emit('presence.state', 7)
    return hook
  }
  /** Closes every socket before it opens until the five retries are used up. */
  async function exhaustRetries() {
    for (const delay of BACKOFF) {
      act(() => lastSocket().serverClose())
      await tick(delay)
    }
    act(() => lastSocket().serverClose())
  }
  async function lost() {
    const hook = await connected()
    await exhaustRetries()
    expect(hook.result.current.status).toBe('lost')
    return hook
  }

  // [F1224-746]
  it('a lost line comes back', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')

    for (const name of names) {
      const { result, unmount } = await lost()
      const before = posts().length
      signals[name](result)
      // at once, not after a wait
      expect(result.current.status).toBe('reconnecting')
      expect(posts()).toHaveLength(before + 1)
      expect(posts()[before]).toMatchObject({ resume_id: STORED, last_seq: 7 })
      await tick()
      // and failing again, the whole five retries are there again
      let count = before + 1
      for (const delay of BACKOFF) {
        act(() => lastSocket().serverClose())
        await tick(delay - 1)
        expect(posts()).toHaveLength(count)
        await tick(1)
        expect(posts()).toHaveLength(++count)
      }
      act(() => lastSocket().serverClose())
      expect(result.current.status).toBe('lost')
      unmount()
    }

    // waiting for the next retry: only the network and the button cut it short
    for (const name of ['online', 'reconnect'] as const) {
      const { result, unmount } = await connected()
      act(() => lastSocket().serverClose())
      signals.focus()
      signals.visible()
      expect(posts()).toHaveLength(1)
      signals[name](result)
      expect(posts()).toHaveLength(2)
      await tick()
      const held = counts()
      await tick(60_000)
      expect(counts()).toEqual(held)
      unmount()
    }

    // a POST on its way, after a loss
    {
      const { result, unmount } = await lost()
      vi.mocked(apiFetch).mockReturnValueOnce(new Promise(() => {}))
      const before = posts().length
      for (let i = 0; i < 3; i++) signals.online()
      expect(posts()).toHaveLength(before + 1)
      await fireAll(result)
      expect(posts()).toHaveLength(before + 1)
      unmount()
    }
    // a POST on its way, from a retry
    {
      const { result, unmount } = await connected()
      act(() => lastSocket().serverClose())
      vi.mocked(apiFetch).mockReturnValueOnce(new Promise(() => {}))
      await tick(1000)
      expect(posts()).toHaveLength(2)
      await fireAll(result)
      expect(posts()).toHaveLength(2)
      unmount()
    }

    // a socket that has not opened yet, after a loss and after a retry
    {
      const { result, unmount } = await lost()
      signals.online()
      await tick()
      const held = counts()
      await fireAll(result)
      expect(counts()).toEqual(held)
      unmount()
    }
    {
      const { result, unmount } = await connected()
      act(() => lastSocket().serverClose())
      await tick(1000)
      const held = counts()
      expect(held).toEqual([2, 2])
      await fireAll(result)
      expect(counts()).toEqual(held)
      unmount()
    }

    // connected
    {
      const { result, unmount } = await connected()
      const held = counts()
      await fireAll(result)
      expect(counts()).toEqual(held)
      unmount()
    }

    // waiting out a 409
    {
      FakeWebSocket.reset()
      localStorage.setItem(KEY, STORED)
      vi.mocked(apiFetch).mockReset()
      vi.mocked(apiFetch).mockRejectedValue(new ApiError(409, '409'))
      const { result, unmount } = await mount()
      await fireAll(result)
      expect(posts()).toHaveLength(1)
      await tick(1000)
      expect(posts()).toHaveLength(2)
      unmount()
    }

    // gone
    {
      const { result, unmount } = await lost()
      const held = counts()
      unmount()
      await fireAll(result)
      expect(counts()).toEqual(held)
    }
  })

  // [F1224-746]
  it('a revoked sign-in, an unsupported client and a 401 stay down', async () => {
    vi.useFakeTimers()
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    const stays = async (channel: { current: { status: string; reconnect: () => void } }) => {
      expect(channel.current.status).toBe('degraded')
      const held = counts()
      await fireAll(channel)
      await tick(60_000)
      expect(counts()).toEqual(held)
      expect(channel.current.status).toBe('degraded')
    }
    for (const reason of ['session revoked', 'unsupported']) {
      const { result, unmount } = await connected()
      act(() => lastSocket().serverClose(1008, reason))
      await stays(result)
      unmount()
    }
    FakeWebSocket.reset()
    vi.mocked(apiFetch).mockReset()
    vi.mocked(apiFetch).mockRejectedValue(new ApiError(401, '401'))
    const { result, unmount } = await mount()
    await stays(result)
    unmount()
  })
})
