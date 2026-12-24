import { useCallback, useEffect, useRef, useState } from 'react'
import { apiFetch } from '../lib/api'
import type { AnswerVersion, ClientFrame } from '../types/presence'

// [F1209-33] Control-channel client for /presence: creates a session over HTTP,
// then opens the same-origin WebSocket. No auto-reconnect (that is slice 8c).

export type ChannelStatus = 'connecting' | 'open' | 'degraded'

export type ServerFrameType = 'presence.state' | 'runtime.step' | 'runtime.result'

export interface ServerFrame {
  type: ServerFrameType
  seq: number
  payload: Record<string, unknown>
}

export type WebSocketCtor = new (url: string) => WebSocket

interface UseControlChannelOptions {
  onFrame: (frame: ServerFrame) => void
  /** Injectable for tests; defaults to the global WebSocket. */
  webSocketCtor?: WebSocketCtor
}

interface ControlChannel {
  status: ChannelStatus
  /** Returns false (and sends nothing) when the channel is not open. */
  send: (text: string) => boolean
  /** [F1224-361] Asks the stronger model to answer a turn again. Same return as send. */
  retry: (turnId: string) => boolean
  /** [F1224-362] Tells the server which version of a turn is on screen. Same return as send. */
  select: (turnId: string, version: AnswerVersion) => boolean
}

const API_BASE: string = import.meta.env.VITE_API_BASE_URL ?? ''

const KNOWN_TYPES: ReadonlySet<string> = new Set(['presence.state', 'runtime.step', 'runtime.result'])

/**
 * ws/wss URL for the control channel. A non-empty `base` (an absolute URL) supplies
 * the host; otherwise the page origin does. The scheme follows the page protocol only.
 */
export function buildControlUrl(base: string, origin: string, protocol: string, id: string): string {
  const host = new URL(base !== '' ? base : origin).host
  const scheme = protocol === 'https:' ? 'wss:' : 'ws:'
  return `${scheme}//${host}/api/presence/sessions/${id}/control`
}

function parseFrame(data: unknown): ServerFrame | null {
  if (typeof data !== 'string') return null
  let raw: unknown
  try {
    raw = JSON.parse(data)
  } catch {
    return null
  }
  if (typeof raw !== 'object' || raw === null) return null
  const obj = raw as Record<string, unknown>
  if (typeof obj.type !== 'string' || !KNOWN_TYPES.has(obj.type)) return null
  if (typeof obj.seq !== 'number' || !Number.isFinite(obj.seq)) return null
  const payload = typeof obj.payload === 'object' && obj.payload !== null ? (obj.payload as Record<string, unknown>) : {}
  return { type: obj.type as ServerFrameType, seq: obj.seq, payload }
}

export function useControlChannel({ onFrame, webSocketCtor }: UseControlChannelOptions): ControlChannel {
  const [status, setStatus] = useState<ChannelStatus>('connecting')
  const socketRef = useRef<WebSocket | null>(null)
  const onFrameRef = useRef(onFrame)
  const ctorRef = useRef(webSocketCtor)

  useEffect(() => {
    onFrameRef.current = onFrame
    ctorRef.current = webSocketCtor
  })

  useEffect(() => {
    let disposed = false
    let lastSeq = 0
    let ws: WebSocket | null = null

    const degrade = () => {
      if (!disposed) setStatus('degraded')
    }

    apiFetch<{ id: string }>('/api/presence/sessions', { method: 'POST' })
      .then(({ id }) => {
        if (disposed) return
        const Ctor: WebSocketCtor = ctorRef.current ?? WebSocket
        ws = new Ctor(buildControlUrl(API_BASE, window.location.origin, window.location.protocol, id))
        socketRef.current = ws
        ws.onopen = () => {
          if (!disposed) setStatus('open')
        }
        ws.onmessage = (ev: MessageEvent) => {
          if (disposed) return
          const frame = parseFrame(ev.data)
          if (frame === null || frame.seq <= lastSeq) return
          lastSeq = frame.seq
          onFrameRef.current(frame)
        }
        // [F1224-284] The server closes the socket when a sign-in is revoked. Ask
        // once: a 401 makes apiFetch show the login page, anything else is
        // ignored. Only onclose asks, so an error followed by a close asks once.
        ws.onclose = () => {
          degrade()
          if (!disposed) apiFetch('/api/sessions').catch(() => {})
        }
        ws.onerror = degrade
      })
      .catch(degrade)

    return () => {
      disposed = true
      socketRef.current = null
      ws?.close()
    }
  }, [])

  const post = useCallback((frame: ClientFrame): boolean => {
    const ws = socketRef.current
    if (ws === null || ws.readyState !== 1) return false
    ws.send(JSON.stringify(frame))
    return true
  }, [])

  const send = useCallback((text: string) => post({ type: 'user.text', payload: { text } }), [post])
  const retry = useCallback(
    (turnId: string) => post({ type: 'answer.retry', payload: { turn_id: turnId } }),
    [post],
  )
  const select = useCallback(
    (turnId: string, version: AnswerVersion) =>
      post({ type: 'answer.select', payload: { turn_id: turnId, version } }),
    [post],
  )

  return { status, send, retry, select }
}
