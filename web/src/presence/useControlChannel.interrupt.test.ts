import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook } from '@testing-library/react'
import { useControlChannel, type ServerFrame, type WebSocketCtor } from './useControlChannel'
import { FakeWebSocket } from './fakeWebSocket'

vi.mock('../lib/api', async () => ({
  ...(await vi.importActual<typeof import('../lib/api')>('../lib/api')),
  apiFetch: vi.fn(),
}))
import { apiFetch } from '../lib/api'

const ctor = FakeWebSocket as unknown as WebSocketCtor
const STORED = '11111111-2222-4333-8444-555555555555'
const OTHER = '99999999-2222-4333-8444-555555555555'

const tick = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms))
const lastSocket = () => FakeWebSocket.instances[FakeWebSocket.instances.length - 1]
const posts = () =>
  vi
    .mocked(apiFetch)
    .mock.calls.filter(([path]) => path === '/api/presence/sessions')
    .map(([, init]) => JSON.parse(String(init?.body)) as { resume_id?: string; last_seq?: number })

async function mount() {
  const frames: ServerFrame[] = []
  const hook = renderHook(() => useControlChannel({ onFrame: (f) => frames.push(f), webSocketCtor: ctor }))
  await tick()
  act(() => lastSocket().open())
  return { ...hook, frames }
}

const emit = (type: string, seq: number, payload: Record<string, unknown> = {}) =>
  act(() => lastSocket().emit({ type, seq, payload }))
const result = (seq: number) => emit('runtime.result', seq, { status: 'completed' })

beforeEach(() => {
  vi.useFakeTimers()
  localStorage.clear()
  FakeWebSocket.reset()
  vi.mocked(apiFetch).mockReset()
  vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: false })
})

afterEach(() => {
  vi.useRealTimers()
})

describe('useControlChannel interrupt', () => {
  // [F1224-507]
  it('resets pending acks on a new socket', async () => {
    // a dropped line: the ack will never come
    const first = await mount()
    result(1)
    act(() => {
      expect(first.result.current.interrupt()).toBe(true)
    })
    result(2)
    emit('runtime.step', 3)
    expect(first.frames.map((f) => f.seq)).toEqual([1])
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: true })
    act(() => lastSocket().serverClose())
    await tick(1000)
    // dropped frames were still received
    expect(posts()[1].last_seq).toBe(3)
    act(() => lastSocket().open())
    result(4)
    expect(first.frames.map((f) => f.seq)).toEqual([1, 4])
    first.unmount()

    // a new conversation
    FakeWebSocket.reset()
    localStorage.clear()
    vi.mocked(apiFetch).mockResolvedValue({ id: STORED, resumed: false })
    const second = await mount()
    act(() => {
      second.result.current.interrupt()
    })
    vi.mocked(apiFetch).mockResolvedValue({ id: OTHER, resumed: false })
    act(() => {
      second.result.current.startNew()
    })
    await tick()
    act(() => lastSocket().open())
    result(1)
    expect(second.frames.map((f) => f.seq)).toEqual([1])
  })

  // [F1224-509]
  it('remembers the conversation only for a stopped proposal', async () => {
    const stored = () => localStorage.getItem('wbt.presence.session')
    const { result: channel, frames } = await mount()
    const ack = (seq: number, proposal: boolean) =>
      emit('runtime.interrupted', seq, { outcome: 'cancelled', proposal })
    act(() => {
      channel.current.interrupt()
    })
    // the stopped run's result says nothing about the conversation
    result(1)
    expect(stored()).toBeNull()
    ack(2, false)
    expect(stored()).toBeNull()
    act(() => {
      channel.current.interrupt()
    })
    ack(3, true)
    expect(stored()).toBe(STORED)
    expect(frames.map((f) => f.type)).toEqual(['runtime.interrupted', 'runtime.interrupted'])
  })
})
