import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, apiFetch } from '../lib/api'
import type { AnswerVersion, ClientFrame, SessionRequest, SessionResponse } from '../types/presence'
import { readSessionPointer, removeSessionPointerIf, writeSessionPointer } from './sessionPointer'

// [F1209-33] Control-channel client for /presence: creates (or resumes) a session
// over HTTP, then opens the same-origin WebSocket. A line that drops is
// reconnected on its own, resuming the same conversation.

// [F1224-746] 'lost' comes back by itself (network, tab, button); 'degraded'
// never does: the sign-in is gone or this client is not supported.
export type ChannelStatus = 'connecting' | 'reconnecting' | 'open' | 'lost' | 'degraded'

/** What the connection is doing. Only `lost` and `waiting` may be cut short. */
type Phase = 'posting' | 'opening' | 'open' | 'waiting' | 'conflict' | 'lost' | 'degraded'

// [F1224-676] the one list: the type and the check on arrival both come from it
const SERVER_FRAME_TYPES = [
  'presence.state',
  'runtime.step',
  'runtime.result',
  'context.updated',
  'runtime.interrupted',
] as const

export type ServerFrameType = (typeof SERVER_FRAME_TYPES)[number]

export interface ServerFrame {
  type: ServerFrameType
  seq: number
  payload: Record<string, unknown>
}

export type WebSocketCtor = new (url: string) => WebSocket

/** Why the transcript on screen no longer belongs to the session. */
export type ResetCause = 'not_restored' | 'taken_over' | 'requested'

interface UseControlChannelOptions {
  onFrame: (frame: ServerFrame) => void
  /** [F1224-416] The server is now on another conversation. */
  onReset?: (cause: ResetCause) => void
  /** [F1224-416] A socket closed under us: nothing in flight will finish. */
  onDisconnect?: () => void
  /** Injectable for tests; defaults to the global WebSocket. */
  webSocketCtor?: WebSocketCtor
}

interface ControlChannel {
  status: ChannelStatus
  /** Returns false (and sends nothing) when the channel is not open. */
  send: (text: string, imageId?: string) => boolean
  /** [F1224-361] Asks the stronger model to answer a turn again. Same return as send. */
  retry: (turnId: string) => boolean
  /** [F1224-362] Tells the server which version of a turn is on screen. Same return as send. */
  select: (turnId: string, version: AnswerVersion) => boolean
  /** [F1224-504] Stops the run in flight. Same return as send. */
  interrupt: () => boolean
  /** [F1224-417] Drops this conversation and opens a new one. Same return as send. */
  startNew: () => boolean
  /** [F1224-746] Connects now if the line is lost or waiting to retry; otherwise nothing. */
  reconnect: () => void
}

const API_BASE: string = import.meta.env.VITE_API_BASE_URL ?? ''

const KNOWN_TYPES: ReadonlySet<string> = new Set(SERVER_FRAME_TYPES)

// [F1224-411] waits before reconnect attempts 1..5, and how long a line must
// stay open before the count starts over (else a line that is closed right after
// opening would be retried every second for ever).
const RETRY_DELAYS_MS = [1000, 2000, 4000, 8000, 16000]
const STABLE_AFTER_MS = 10_000
// [F1224-412] a 409 means the old line has not been torn down yet (or another tab
// holds the conversation): ask again every second, this many times in all.
const CONFLICT_LIMIT = 8
const CONFLICT_DELAY_MS = 1000

/** A v4 UUID from getRandomValues: randomUUID exists only in secure contexts. */
function newClientId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  return hex.replace(/^(.{8})(.{4})(.{4})(.{4})/, '$1-$2-$3-$4-')
}

/** One per page load, in memory only: lets the server recognise this tab's own stale socket. */
const CLIENT_ID = newClientId()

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

export function useControlChannel({
  onFrame,
  onReset,
  onDisconnect,
  webSocketCtor,
}: UseControlChannelOptions): ControlChannel {
  const [status, setStatus] = useState<ChannelStatus>('connecting')
  const socketRef = useRef<WebSocket | null>(null)
  /** [F1224-507] Interrupts sent on this socket that the server has not answered yet. */
  const pendingAcksRef = useRef(0)
  const startNewRef = useRef<() => boolean>(() => false)
  const reconnectRef = useRef<() => void>(() => {})
  const onFrameRef = useRef(onFrame)
  const onResetRef = useRef(onReset)
  const onDisconnectRef = useRef(onDisconnect)
  const ctorRef = useRef(webSocketCtor)

  useEffect(() => {
    onFrameRef.current = onFrame
    onResetRef.current = onReset
    onDisconnectRef.current = onDisconnect
    ctorRef.current = webSocketCtor
  })

  useEffect(() => {
    let disposed = false
    let lastSeq = 0
    let ws: WebSocket | null = null
    let retryTimer: ReturnType<typeof setTimeout> | undefined
    let stableTimer: ReturnType<typeof setTimeout> | undefined
    let attempts = 0
    // [F1224-413] read once per mount; reconnects use this memory copy only
    let resumeId = readSessionPointer()
    /** The session of the last successful POST; `lastSeq` counts its frames. */
    let currentId: string | null = null
    /** The session whose id has been stored, once per conversation. */
    let storedId: string | null = null
    let conflicts = 0
    /** Set once the 409s ran out, until the new conversation has arrived. */
    let takingOver = false
    let phase: Phase = 'posting'

    const degrade = () => {
      phase = 'degraded'
      if (!disposed) setStatus('degraded')
    }

    const lose = () => {
      phase = 'lost'
      if (!disposed) setStatus('lost')
    }

    // [F1224-411] one attempt = POST plus socket; either one failing uses one up
    const retryLater = () => {
      if (attempts >= RETRY_DELAYS_MS.length) {
        lose()
        return
      }
      phase = 'waiting'
      setStatus('reconnecting')
      retryTimer = setTimeout(connect, RETRY_DELAYS_MS[attempts++])
    }

    // [F1224-746] Connect now, with all the retries again. Never while a POST or a
    // socket is on its way: there is only ever one line.
    const comeBack = (alsoWhileWaiting: boolean) => {
      if (disposed || !(phase === 'lost' || (alsoWhileWaiting && phase === 'waiting'))) return
      clearTimeout(retryTimer)
      attempts = 0
      setStatus('reconnecting')
      connect()
    }

    const openSocket = (id: string) => {
      const Ctor: WebSocketCtor = ctorRef.current ?? WebSocket
      const url = buildControlUrl(API_BASE, window.location.origin, window.location.protocol, id)
      ws = new Ctor(`${url}?client_id=${CLIENT_ID}`)
      socketRef.current = ws
      // [F1224-507] an answer owed by the old socket never arrives
      pendingAcksRef.current = 0
      phase = 'opening'
      ws.onopen = () => {
        if (disposed) return
        phase = 'open'
        setStatus('open')
        stableTimer = setTimeout(() => {
          attempts = 0
        }, STABLE_AFTER_MS)
      }
      ws.onmessage = (ev: MessageEvent) => {
        if (disposed) return
        const frame = parseFrame(ev.data)
        if (frame === null || frame.seq <= lastSeq) return
        lastSeq = frame.seq
        // [F1224-507] Until the server has answered every interrupt, these still belong
        // to a run that was stopped: received (lastSeq moved), never shown.
        if (frame.type === 'runtime.interrupted') {
          pendingAcksRef.current = Math.max(0, pendingAcksRef.current - 1)
        } else if (pendingAcksRef.current > 0 && frame.type !== 'context.updated') {
          return
        }
        // [F1224-413] worth resuming only once a run has been accepted
        // [F1224-790] REASONING says so at once: a reload may come before the result
        // [F1224-509] a run stopped after it proposed was accepted too, and sends no result
        const accepted =
          (frame.type === 'presence.state' && frame.payload.state === 'REASONING') ||
          (frame.type === 'runtime.result' && frame.payload.status !== 'rejected') ||
          (frame.type === 'runtime.interrupted' && frame.payload.proposal === true)
        if (accepted && storedId !== currentId) {
          storedId = currentId
          resumeId = currentId
          if (currentId !== null) writeSessionPointer(currentId)
        }
        onFrameRef.current(frame)
      }
      // No onerror: the browser always follows an error with a close, which decides.
      // [F1224-410] the close reason decides between stopping and reconnecting
      ws.onclose = (ev: CloseEvent) => {
        if (disposed) return
        clearTimeout(stableTimer)
        onDisconnectRef.current?.()
        if (ev.reason === 'session revoked') {
          degrade()
          // [F1224-284] Ask once: a 401 makes apiFetch show the login page.
          apiFetch('/api/sessions').catch(() => {})
          return
        }
        if (ev.reason === 'unsupported') {
          degrade()
          return
        }
        retryLater()
      }
    }

    function connect(initial = false) {
      phase = 'posting'
      const body: SessionRequest = { client_id: CLIENT_ID }
      if (resumeId !== null) {
        body.resume_id = resumeId
        body.last_seq = lastSeq
      }
      const sent = body.resume_id
      apiFetch<SessionResponse>('/api/presence/sessions', { method: 'POST', body: JSON.stringify(body) })
        .then(({ id, resumed }) => {
          // [F1224-676] the session never connected to is reaped by the server
          // (internal/presence/session.go, reapAfter)
          if (disposed) return
          conflicts = 0
          // [F1224-413] another session numbers its frames from the start again
          if (id !== currentId) lastSeq = 0
          currentId = id
          if (resumed === true) resumeId = id
          else if (sent !== undefined) {
            resumeId = null
            // [F1224-414] unless another tab has stored its own id meanwhile
            removeSessionPointerIf(sent)
            onResetRef.current?.('not_restored')
          }
          if (takingOver) {
            takingOver = false
            onResetRef.current?.('taken_over')
          }
          openSocket(id)
        })
        .catch((err: unknown) => {
          if (disposed) return
          // [F1224-412] these retries do not use up the backoff. The stored id
          // stays: the other tab is still using it.
          if (err instanceof ApiError && err.status === 409 && sent !== undefined) {
            if (++conflicts >= CONFLICT_LIMIT) {
              resumeId = null
              takingOver = true
              conflicts = 0
            }
            phase = 'conflict'
            setStatus('reconnecting')
            retryTimer = setTimeout(connect, CONFLICT_DELAY_MS)
            return
          }
          conflicts = 0
          // 401: apiFetch has already shown the login page. A first load with
          // nothing to resume does not retry on a timer.
          if (err instanceof ApiError && err.status === 401) degrade()
          else if (initial && sent === undefined) lose()
          else retryLater()
        })
    }

    // [F1224-417]
    startNewRef.current = () => {
      const old = ws
      if (disposed || old === null || old.readyState !== 1) return false
      const frame: ClientFrame = { type: 'user.new_conversation' }
      old.send(JSON.stringify(frame))
      // Detached before closing: a late frame or close from it must change nothing.
      old.onopen = null
      old.onmessage = null
      old.onclose = null
      old.close()
      clearTimeout(stableTimer)
      removeSessionPointerIf(currentId)
      resumeId = null
      currentId = null
      setStatus('connecting')
      onResetRef.current?.('requested')
      connect()
      return true
    }

    // [F1224-746] the network or the button may also cut a wait short; a tab that
    // is looked at again only revives a lost line
    reconnectRef.current = () => comeBack(true)
    const onOnline = () => comeBack(true)
    const onFocus = () => comeBack(false)
    const onVisibility = () => {
      if (document.visibilityState === 'visible') comeBack(false)
    }
    window.addEventListener('online', onOnline)
    window.addEventListener('focus', onFocus)
    document.addEventListener('visibilitychange', onVisibility)

    connect(true)

    return () => {
      window.removeEventListener('online', onOnline)
      window.removeEventListener('focus', onFocus)
      document.removeEventListener('visibilitychange', onVisibility)
      disposed = true
      clearTimeout(retryTimer)
      clearTimeout(stableTimer)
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

  // [F1224-544]
  const send = useCallback(
    (text: string, imageId?: string) =>
      post({ type: 'user.text', payload: imageId ? { text, image_id: imageId } : { text } }),
    [post],
  )
  const retry = useCallback(
    (turnId: string) => post({ type: 'answer.retry', payload: { turn_id: turnId } }),
    [post],
  )
  const select = useCallback(
    (turnId: string, version: AnswerVersion) =>
      post({ type: 'answer.select', payload: { turn_id: turnId, version } }),
    [post],
  )

  // [F1224-504]
  const interrupt = useCallback(() => {
    if (!post({ type: 'user.interrupt' })) return false
    // [F1224-507] a count, not a flag: each one gets its own answer
    pendingAcksRef.current += 1
    return true
  }, [post])

  const startNew = useCallback(() => startNewRef.current(), [])
  const reconnect = useCallback(() => reconnectRef.current(), [])

  return { status, send, retry, select, interrupt, startNew, reconnect }
}
