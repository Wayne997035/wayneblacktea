import { useCallback, useRef, useState } from 'react'
import type { KeyboardEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { CoreState } from './CoreState'
import { TodayMeta, TodayPanel } from './TodayPanel'
import { ApprovalCards } from './ApprovalCards'
import { isActionable, useApprovalClock, useApprovals, useRefreshApprovals } from '../hooks/useApprovals'
import { useRefreshToday } from '../hooks/useToday'
import { useControlChannel } from './useControlChannel'
import type { ServerFrame, WebSocketCtor } from './useControlChannel'

// [F1209-34] Presence chat page. TASTE-DEFERRED: layout/colors use existing theme vars.
// Transcript lives in component state only: reloading starts a new conversation.

const MAX_TEXT_RUNES = 4000

// Codes with a dedicated sentence; everything else uses presence.error.generic.
const KNOWN_ERROR_CODES: ReadonlySet<string> = new Set(['busy', 'invalid_text', 'model_error', 'runtime_unavailable'])

type Entry =
  | { id: number; role: 'user'; text: string }
  | { id: number; role: 'assistant'; text: string }
  | { id: number; role: 'error'; code: string }
  // [F1224-323] A run that ended in a proposal: our own sentence, never the server's.
  | { id: number; role: 'proposal' }

interface ChatViewProps {
  /** Injectable for tests; defaults to the global WebSocket. */
  webSocketCtor?: WebSocketCtor
}

function errorKey(code: unknown): string {
  return typeof code === 'string' && KNOWN_ERROR_CODES.has(code) ? `presence.error.${code}` : 'presence.error.generic'
}

export function ChatView({ webSocketCtor }: ChatViewProps) {
  const { t } = useTranslation()
  const [entries, setEntries] = useState<Entry[]>([])
  const [draft, setDraft] = useState('')
  const [running, setRunning] = useState(false)
  const [step, setStep] = useState<number | null>(null)
  const [serverState, setServerState] = useState('PREPARING')
  const [failed, setFailed] = useState(false)
  const nextId = useRef(1)
  const runningRef = useRef(false)
  const refreshToday = useRefreshToday()
  const refreshApprovals = useRefreshApprovals()
  const { data: approvals } = useApprovals()
  const now = useApprovalClock(approvals)

  const onFrame = useCallback((frame: ServerFrame) => {
    if (frame.type === 'presence.state') {
      if (typeof frame.payload.state === 'string') setServerState(frame.payload.state)
      setFailed(false)
      return
    }
    if (frame.type === 'runtime.step') {
      setStep(typeof frame.payload.turn === 'number' ? frame.payload.turn : 0)
      return
    }
    // runtime.result
    // [F1224-287] any outcome may have changed the data
    refreshToday()
    // [F1224-323] and may have proposed a write
    void refreshApprovals()
    runningRef.current = false
    setRunning(false)
    setStep(null)
    const { status, text, error_code: code, finish_reason: finishReason } = frame.payload
    const id = nextId.current++
    if (status === 'completed' && finishReason === 'approval_required') {
      setEntries((prev) => [...prev, { id, role: 'proposal' }])
      return
    }
    if (status === 'completed') {
      setEntries((prev) => [...prev, { id, role: 'assistant', text: typeof text === 'string' ? text : '' }])
      return
    }
    // failed / cancelled / rejected / anything else: localized line only, never payload text.
    setEntries((prev) => [...prev, { id, role: 'error', code: typeof code === 'string' ? code : '' }])
    if (status === 'failed') setFailed(true)
  }, [refreshToday, refreshApprovals])

  const { status, send } = useControlChannel({ onFrame, webSocketCtor })

  const runeCount = Array.from(draft).length
  const canSend = status === 'open' && !running && draft.trim() !== '' && runeCount <= MAX_TEXT_RUNES

  const submit = () => {
    if (runningRef.current || !canSend) return
    const text = draft
    runningRef.current = true
    setRunning(true)
    if (!send(text)) {
      runningRef.current = false
      setRunning(false)
      return
    }
    setEntries((prev) => [...prev, { id: nextId.current++, role: 'user', text }])
    setDraft('')
  }

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      submit()
    }
  }

  // [F1224-323] Order: disconnected, error, connecting, waiting for approval, server state.
  const awaitingApproval = !running && (approvals ?? []).some((a) => isActionable(a, now))
  const coreState =
    status === 'degraded'
      ? 'DISCONNECTED'
      : failed
        ? 'ERROR'
        : status === 'connecting'
          ? 'PREPARING'
          : awaitingApproval
            ? 'WAITING_APPROVAL'
            : serverState

  return (
    <div className="flex flex-col gap-4 max-w-3xl" style={{ color: 'var(--color-text-primary)' }}>
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">{t('presence.title')}</h1>
        <div className="flex items-center justify-end gap-3 flex-wrap">
          <TodayMeta />
          <CoreState state={coreState} />
        </div>
      </div>

      {/* [F1224-286] the three blocks keep their own query state and never gate the conversation */}
      <TodayPanel />

      {status === 'degraded' && (
        <div
          role="alert"
          className="rounded-md px-4 py-3 text-sm"
          style={{ background: 'var(--color-error-bg)', color: 'var(--color-error)', border: '1px solid var(--color-error)' }}
        >
          {t('presence.degraded')}
        </div>
      )}

      <div
        role="log"
        aria-label={t('presence.transcript')}
        className="flex flex-col gap-3 min-h-64 rounded-md p-4"
        style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
      >
        {entries.map((entry) =>
          entry.role === 'error' ? (
            <p key={entry.id} className="text-sm" style={{ color: 'var(--color-error)' }}>
              {t(errorKey(entry.code))}
            </p>
          ) : (
            <div
              key={entry.id}
              data-role={entry.role === 'proposal' ? 'assistant' : entry.role}
              className={`max-w-[80%] rounded-lg px-3 py-2 text-sm whitespace-pre-wrap break-words ${entry.role === 'user' ? 'self-end' : 'self-start'}`}
              style={{
                background: entry.role === 'user' ? 'var(--color-bg-hover)' : 'var(--color-bg-input)',
                border: '1px solid var(--color-border)',
              }}
            >
              <span className="sr-only">{entry.role === 'user' ? t('presence.you') : t('presence.assistant')}: </span>
              {entry.role === 'proposal' ? t('approvals.chatProposed') : entry.text}
            </div>
          ),
        )}
        {running && step !== null && (
          <p className="text-sm" style={{ color: 'var(--color-text-muted)' }}>
            {t('presence.stepLine', { turn: step })}
          </p>
        )}
      </div>

      {/* [F1224-323] between the transcript and the composer */}
      <ApprovalCards />

      <div className="flex gap-2 items-end">
        <textarea
          aria-label={t('presence.placeholder')}
          placeholder={t('presence.placeholder')}
          value={draft}
          rows={3}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={onKeyDown}
          className="flex-1 rounded-md px-3 py-2 text-sm"
          style={{ background: 'var(--color-bg-input)', border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }}
        />
        <button
          type="button"
          onClick={submit}
          disabled={!canSend}
          className="rounded-md px-4 py-2 text-sm min-h-11 disabled:opacity-50"
          style={{ background: 'var(--color-accent-blue)', color: 'var(--color-bg-base)' }}
        >
          {t('presence.send')}
        </button>
      </div>
      <p className="text-xs" style={{ color: 'var(--color-text-muted)' }}>
        {t('presence.reloadHint')}
      </p>
    </div>
  )
}
