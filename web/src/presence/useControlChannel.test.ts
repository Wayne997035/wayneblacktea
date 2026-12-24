import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'
import { buildControlUrl, useControlChannel, type ServerFrame, type WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'

vi.mock('../lib/api', () => ({ apiFetch: vi.fn() }))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor

beforeEach(() => {
  FakeWebSocket.reset()
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockResolvedValue({ id: 'sess-1' })
})

afterEach(() => {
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

  // [F1209-33]
  it('goes degraded on unexpected close and does not reconnect', async () => {
    const { result } = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    act(() => FakeWebSocket.instances[0].open())
    expect(result.current.status).toBe('open')
    act(() => FakeWebSocket.instances[0].serverClose())
    expect(result.current.status).toBe('degraded')
    expect(result.current.send('hi')).toBe(false)
    await new Promise((r) => setTimeout(r, 30))
    expect(FakeWebSocket.instances).toHaveLength(1)
    // one call to create the presence session, one sign-in check after the close
    expect(apiFetch).toHaveBeenCalledTimes(2)
  })

  // [F1224-284]
  it('checks the session once after an unexpected close', async () => {
    const checks = () => vi.mocked(apiFetch).mock.calls.filter(([path]) => path === '/api/sessions').length

    const open = renderHook(() => useControlChannel({ onFrame: () => {}, webSocketCtor: ctor }))
    await waitFor(() => expect(FakeWebSocket.instances).toHaveLength(1))
    const ws = FakeWebSocket.instances[0]
    act(() => ws.open())
    vi.mocked(apiFetch).mockRejectedValueOnce(new Error('503: down'))
    act(() => {
      ws.onerror?.()
      ws.serverClose()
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
    second.serverClose()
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
      await waitFor(() => expect(result.current.status).toBe('degraded'))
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
    act(() => ws.serverClose())
    expect(result.current.retry('t1')).toBe(false)
    expect(result.current.select('t1', 2)).toBe(false)
    expect(ws.sent).toHaveLength(2)
  })
})
