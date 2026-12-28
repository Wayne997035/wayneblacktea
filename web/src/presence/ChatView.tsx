import { Fragment, useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import type { ClipboardEvent, KeyboardEvent } from 'react'
import { useTranslation } from 'react-i18next'
import { CoreState } from './CoreState'
import { ComposerAction } from './ComposerAction'
import { TodayMeta, TodayPanel } from './TodayPanel'
import { NoticeLine } from './NoticeLine'
import { ApprovalCards } from './ApprovalCards'
import { ReplyFooter, TryAgainButton } from './ReplyFooter'
import { ConversationSummary } from './ConversationSummary'
import { revealAbove } from './revealAbove'
import { ConnectionLine } from './ConnectionLine'
import { PersonaPanel } from '../components/persona/PersonaPanel'
import type { ReanswerNotice } from './ReplyFooter'
import type { AnswerVersion, InterruptedPayload, Perception, RuntimeResultPayload } from '../types/presence'
import { isActionable, useApprovalClock, useApprovals, useRefreshApprovals } from '../hooks/useApprovals'
import { useRefreshToday } from '../hooks/useToday'
import { useControlChannel } from './useControlChannel'
import type { ResetCause, ServerFrame, WebSocketCtor } from './useControlChannel'
import { useVoiceChat, type VoiceChat } from '../voice/useVoiceChat'
import { VoiceBar, VoiceButton } from '../voice/VoiceControls'
import { ImageRow } from '../image/ImageControls'
import { useImageAttachment, type AttachedImage } from '../image/useImageAttachment'
import { readPerception } from '../image/perception'
import { PerceptionDetails } from '../image/PerceptionDetails'

// [F1209-34] Presence chat page. TASTE-DEFERRED: layout/colors use existing theme vars.
// The transcript lives in component state. A reload or a dropped line resumes the
// same conversation and shows the server's short summary of it.

const MAX_TEXT_RUNES = 4000

// Codes with a dedicated sentence; everything else uses presence.error.generic.
const KNOWN_ERROR_CODES: ReadonlySet<string> = new Set([
  'busy',
  'invalid_text',
  'model_error',
  'runtime_unavailable',
  // [F1224-673]
  'runtime_error',
  'model_refused',
  'rate_limited',
  // [F1224-546]
  'image_expired',
  'image_unavailable',
  'image_daily_limit',
])

interface Answer {
  text: string
  /** [F1224-323] A run that ended in a proposal: our own sentence, never the server's. */
  proposal: boolean
  model: string
  /** [F1224-491] a tool of this run timed out */
  toolTimedOut: boolean
  /** [F1224-588] what was seen in the image, for this version */
  perception: Perception | null
}

// [F1224-362] One reply bubble per turn; asking again adds a version to it.
interface Turn {
  id: number
  role: 'assistant'
  /** "" when the server does not name turns: no re-answer then. */
  turnId: string
  canReanswer: boolean
  versions: Answer[]
  selected: AnswerVersion
  notice: ReanswerNotice | null
  /** [F1224-509] a stopped re-answer had already proposed a write */
  proposed?: boolean
}

interface Question {
  id: number
  role: 'user'
  text: string
  /** [F1224-544] thumbnail of the image sent with it; only this page has it */
  preview?: string
  /** [F1224-791] it had an image, which a reload has lost */
  imageLost?: boolean
  /** [F1224-416] the line dropped before an answer came */
  unfinished?: boolean
  /** [F1224-505] stopped before an answer came; never together with unfinished */
  stopped?: boolean
  /** [F1224-509] the run had already proposed a write when it was stopped */
  proposed?: boolean
}

interface PendingQuestion {
  id: number
  text: string
  image: AttachedImage | null
}

/** [F1224-674] questionId: the question this line answers, if one was waiting */
type Entry = Question | { id: number; role: 'error'; code: string; questionId?: number } | Turn

// [F1224-674] The summary cuts a question after 200 characters and marks the cut.
function summaryHolds(summary: unknown, text: string): boolean {
  const last: unknown = Array.isArray(summary) ? summary[summary.length - 1] : undefined
  const user = (last as { user?: unknown } | null | undefined)?.user
  if (typeof user !== 'string') return false
  return user === text || (user.endsWith('…') && Array.from(user).length > 200 && text.startsWith(user.slice(0, -1)))
}

// [F1224-674] What a resumed conversation must not lose: the last question, if it
// got no answer, with its error lines.
function unanswered(entries: Entry[], summary: unknown): Entry[] {
  const question = entries.filter((e): e is Question => e.role === 'user').pop()
  if (!question) return []
  const errors = entries.filter((e) => e.role === 'error' && e.questionId === question.id)
  // a question that got an error back was not answered; only a cut-off one may have been
  if (question.unfinished) return summaryHolds(summary, question.text) ? [] : [question, ...errors]
  return errors.length > 0 ? [question, ...errors] : []
}

// [F1224-791] The question the server kept because no page was told how it ended.
function toUnfinished(value: unknown, id: number): Question | null {
  const { text, image } = (typeof value === 'object' && value !== null ? value : {}) as Record<string, unknown>
  if (typeof text !== 'string' || text === '') return null
  return { id, role: 'user', text, unfinished: true, imageLost: image === true }
}

type ResultPayload = Partial<Record<keyof RuntimeResultPayload, unknown>>

const asString = (value: unknown): string => (typeof value === 'string' ? value : '')

function toAnswer(payload: ResultPayload, toolTimedOut: boolean): Answer {
  const proposal = payload.finish_reason === 'approval_required'
  const perception = readPerception(payload.perception)
  return { text: proposal ? '' : asString(payload.text), proposal, model: asString(payload.model), toolTimedOut, perception }
}

// [F1224-363]
function noticeFor(code: unknown): ReanswerNotice {
  if (code === 'model_refused') return 'refused'
  // [F1224-548]
  if (code === 'image_expired') return 'imageExpired'
  if (code === 'image_daily_limit') return 'imageDailyLimit'
  // [F1224-673]
  if (code === 'rate_limited') return 'tooFast'
  if (code === 'reanswer_unavailable' || code === 'image_unavailable') return 'unavailable'
  return code === 'busy' ? 'busy' : 'failed'
}

interface ChatViewProps {
  /** Injectable for tests; defaults to the global WebSocket. */
  webSocketCtor?: WebSocketCtor
}

function errorKey(code: unknown): string {
  return typeof code === 'string' && KNOWN_ERROR_CODES.has(code) ? `presence.error.${code}` : 'presence.error.generic'
}

export function ChatView({ webSocketCtor }: ChatViewProps) {
  const { t, i18n } = useTranslation()
  const tooLongId = useId()
  const [entries, setEntries] = useState<Entry[]>([])
  const [draft, setDraft] = useState('')
  const [running, setRunning] = useState(false)
  const [step, setStep] = useState<number | null>(null)
  const [serverState, setServerState] = useState('PREPARING')
  const [failed, setFailed] = useState(false)
  // [F1224-361] the turn being asked again, if any
  const [askingTurn, setAskingTurn] = useState<string | null>(null)
  // [F1224-415] payload of the last context.updated: what a resumed conversation held
  const [summary, setSummary] = useState<Record<string, unknown> | null>(null)
  // [F1224-416]
  const [restoreFailed, setRestoreFailed] = useState(false)
  const nextId = useRef(1)
  /** The question still waiting for its answer. [F1224-546] with what it was made of */
  const pendingRef = useRef<PendingQuestion | null>(null)
  const images = useImageAttachment()
  const { put: putImage } = images
  const inputRef = useRef<HTMLTextAreaElement>(null)
  /** [F1224-509] Turn id of the last re-answer asked for. */
  const retriedRef = useRef('')
  /** [F1224-509] What each unanswered stop hit, oldest first: a question's entry id or a turn id. */
  const stoppedRef = useRef<(number | string)[]>([])
  const hasContentRef = useRef(false)
  const logRef = useRef<HTMLDivElement>(null)
  /** [F1224-670] whether the reader is at the newest entry; scrolled up, they stay put */
  const atBottomRef = useRef(true)
  const composerRef = useRef<HTMLDivElement>(null)
  /** [F1224-742] a message was just sent: bring it above the composer, this once */
  const revealSentRef = useRef(false)
  /** [F1224-491] of the run now reporting its steps; step 1 starts it over */
  const toolTimedOutRef = useRef(false)
  const runningRef = useRef(false)
  // [F1224-514] onFrame and onReset are declared before the voice hook
  const voiceRef = useRef<Pick<VoiceChat, 'read' | 'hush'> | null>(null)
  const refreshToday = useRefreshToday()
  const refreshApprovals = useRefreshApprovals()
  const { data: approvals } = useApprovals()
  const now = useApprovalClock(approvals)

  const patchTurn = useCallback((turnId: string, patch: (turn: Turn) => Partial<Turn>) => {
    setEntries((prev) =>
      prev.map((e) => (e.role === 'assistant' && e.turnId === turnId ? { ...e, ...patch(e) } : e)),
    )
  }, [])

  // Empties the transcript and everything that belonged to it. The draft stays.
  // [F1224-674] `keep` picks the lines that outlive it; by default none.
  const clearTranscript = useCallback((keep: (prev: Entry[]) => Entry[] = () => []) => {
    setEntries(keep)
    setSummary(null)
    setStep(null)
    runningRef.current = false
    setRunning(false)
    setAskingTurn(null)
    setFailed(false)
    pendingRef.current = null
    stoppedRef.current = []
  }, [])

  useEffect(() => {
    hasContentRef.current = entries.length > 0 || summary !== null
  }, [entries, summary])

  // [F1224-416] A first visit and an empty screen are told nothing about a takeover.
  const onReset = useCallback(
    (cause: ResetCause) => {
      // [F1224-417] asking for a new conversation is not a failure to restore one
      if (cause === 'requested') setRestoreFailed(false)
      else if (cause === 'not_restored' || hasContentRef.current) setRestoreFailed(true)
      // [F1224-791] the question the line cut off does not come back with the new conversation:
      // it stays, to be sent again
      clearTranscript((prev) =>
        cause === 'requested' ? [] : unanswered(prev, undefined).filter((e) => e.role === 'user' && e.unfinished),
      )
      // [F1224-515] whatever was being read belongs to the old conversation
      voiceRef.current?.hush()
    },
    [clearTranscript],
  )

  // [F1224-546] No answer came: the words and the image go back where they were
  // typed, unless something newer is there. Only for questions with an image.
  const giveBack = useCallback(
    ({ text, image }: PendingQuestion, code?: unknown) => {
      if (!image) return
      setDraft((prev) => (prev.trim() === '' ? text : prev))
      // the server no longer has it: the user has to attach it again
      if (code !== 'image_expired') putImage(image)
    },
    [putImage],
  )

  // [F1224-416] the question in flight stays, marked; a re-answer is just dropped
  const onDisconnect = useCallback(() => {
    const pending = pendingRef.current
    pendingRef.current = null
    stoppedRef.current = []
    runningRef.current = false
    setRunning(false)
    setStep(null)
    setAskingTurn(null)
    // [F1224-671] a dropped line is the next thing that happened
    setFailed(false)
    if (pending === null) return
    setEntries((prev) => prev.map((e) => (e.id === pending.id && e.role === 'user' ? { ...e, unfinished: true } : e)))
    giveBack(pending)
  }, [giveBack])

  const onFrame = useCallback((frame: ServerFrame) => {
    if (frame.type === 'presence.state') {
      // [F1224-671] not the lamp: the server says READY right after a failure
      if (typeof frame.payload.state === 'string') setServerState(frame.payload.state)
      return
    }
    if (frame.type === 'runtime.step') {
      if (frame.payload.turn === 1) toolTimedOutRef.current = false
      if (frame.payload.alert === true) toolTimedOutRef.current = true
      setStep(typeof frame.payload.turn === 'number' ? frame.payload.turn : 0)
      return
    }
    // [F1224-415] the summary replaces the transcript, it is never appended
    if (frame.type === 'context.updated') {
      // [F1224-674] the summary has no unanswered question: that one stays under it
      // [F1224-791] a page that was reloaded has none of its own: it gets the server's
      const kept = toUnfinished(frame.payload.unfinished, nextId.current++)
      clearTranscript((prev) => {
        const own = unanswered(prev, frame.payload.summary)
        return own.length > 0 || kept === null ? own : [kept]
      })
      setSummary(frame.payload)
      refreshToday()
      void refreshApprovals()
      return
    }
    // [F1224-507] The answer to a stop. By now another run may be going, so it
    // never touches the lock, the step line or the state.
    if (frame.type === 'runtime.interrupted') {
      refreshToday()
      void refreshApprovals()
      // [F1224-509] the server answers in order: this one is for the oldest stop
      const target = stoppedRef.current.shift()
      const { proposal } = frame.payload as Partial<Record<keyof InterruptedPayload, unknown>>
      if (target === undefined || proposal !== true) return
      if (typeof target === 'string') patchTurn(target, () => ({ proposed: true }))
      else setEntries((prev) => prev.map((e) => (e.id === target && e.role === 'user' ? { ...e, proposed: true } : e)))
      return
    }
    // runtime.result
    // [F1224-287] any outcome may have changed the data
    refreshToday()
    // [F1224-323] and may have proposed a write
    void refreshApprovals()
    const payload = frame.payload as ResultPayload
    const { status, error_code: code } = payload
    const turnId = asString(payload.turn_id)
    const retried = payload.retry === true
    if (retried) setAskingTurn((prev) => (prev === turnId ? null : prev))
    const asked = pendingRef.current
    // [F1224-361] a busy rejection means another run still holds the lock
    if (!(retried && status === 'rejected' && code === 'busy')) {
      runningRef.current = false
      pendingRef.current = null
      setRunning(false)
      setStep(null)
    }
    // [F1224-514] one place for first answers and re-answers
    if (status === 'completed') {
      voiceRef.current?.read(asString(payload.text), payload.finish_reason === 'approval_required')
    }
    // [F1224-362] [F1224-363] a re-answer changes its own bubble and never adds one
    if (retried) {
      if (status === 'completed') {
        const again = toAnswer(payload, toolTimedOutRef.current) // read now, not when React applies the patch
        patchTurn(turnId, (turn) => ({ versions: [turn.versions[0], again], selected: 2 }))
        return
      }
      patchTurn(turnId, () => ({ notice: noticeFor(code) }))
      if (status === 'failed') setFailed(true)
      return
    }
    const id = nextId.current++
    if (status === 'completed') {
      const turn: Turn = {
        id,
        role: 'assistant',
        turnId,
        canReanswer: payload.can_reanswer === true,
        versions: [toAnswer(payload, toolTimedOutRef.current)],
        selected: 1,
        notice: null,
      }
      setEntries((prev) => [...prev, turn])
      return
    }
    // failed / cancelled / rejected / anything else: localized line only, never payload text.
    setEntries((prev) => [...prev, { id, role: 'error', code: typeof code === 'string' ? code : '', questionId: asked?.id }])
    if (status === 'failed') setFailed(true)
    // [F1224-546]
    if (asked) giveBack(asked, code)
  }, [refreshToday, refreshApprovals, patchTurn, clearTranscript, giveBack])

  const { status, send, retry, select, interrupt, startNew, reconnect } = useControlChannel({ onFrame, onReset, onDisconnect, webSocketCtor })

  // [F1224-361] the ref, not the redrawn button, is what stops a second click
  const askAgain = (turnId: string) => {
    if (runningRef.current || status !== 'open') return
    runningRef.current = true
    setRunning(true)
    if (!retry(turnId)) {
      runningRef.current = false
      setRunning(false)
      return
    }
    retriedRef.current = turnId
    setFailed(false)
    setAskingTurn(turnId)
    patchTurn(turnId, () => ({ notice: null }))
  }

  // [F1224-362] the next question follows the version on screen
  const showVersion = (turnId: string, version: AnswerVersion) => {
    select(turnId, version)
    patchTurn(turnId, () => ({ selected: version }))
  }

  // [F1224-504] the ref, not the redrawn button, says whether there is a run to stop
  // [F1224-505] the screen is unlocked here, without waiting for the server
  const stop = (byKeyboard: boolean) => {
    // false: the line is already gone, and the disconnect handling takes it from here
    if (!runningRef.current || !interrupt()) return
    const pending = pendingRef.current
    pendingRef.current = null
    // [F1224-509] no question waiting means the run is a re-answer
    stoppedRef.current.push(pending?.id ?? retriedRef.current)
    runningRef.current = false
    setRunning(false)
    setStep(null)
    // [F1224-508] a stopped re-answer leaves its bubble exactly as before it was asked
    setAskingTurn(null)
    setFailed(false)
    setServerState('READY')
    // [F1224-506] with an empty draft the button turns disabled and would drop the focus.
    // Not for pointers: focusing would pop up a phone's keyboard.
    if (byKeyboard) inputRef.current?.focus()
    if (pending === null) return
    setEntries((prev) => prev.map((e) => (e.id === pending.id && e.role === 'user' ? { ...e, stopped: true } : e)))
  }

  // [F1224-363] no re-answer at or before a turn that proposed a write
  const lastProposal = entries.reduce(
    (last, e, i) =>
      // [F1224-509] a proposal that was stopped leaves no version, only the mark
      e.role !== 'error' && (e.proposed || (e.role === 'assistant' && e.versions.some((v) => v.proposal))) ? i : last,
    -1,
  )

  const runeCount = Array.from(draft).length
  // [F1224-672]
  const tooLong = runeCount > MAX_TEXT_RUNES
  // [F1224-544] an image alone is enough to send, one still uploading is not
  const canSend =
    status === 'open' &&
    !running &&
    !images.preparing &&
    (draft.trim() !== '' || images.image !== null) &&
    !tooLong

  const attached = (): AttachedImage | null => {
    const slot = images.peek()
    return slot.status === 'ready' ? slot.image : null
  }

  // The one way out for a message, wherever its text came from. False: nothing was sent.
  // [F1224-544] Never without an image the user is still waiting for.
  const sendText = (text: string, image: AttachedImage | null = attached()): boolean => {
    if (runningRef.current || status !== 'open' || images.peek().status === 'preparing') return false
    runningRef.current = true
    setRunning(true)
    if (!send(text, image?.id)) {
      runningRef.current = false
      setRunning(false)
      return false
    }
    const id = nextId.current++
    pendingRef.current = { id, text, image }
    // [F1224-670] what the user just said is brought into view wherever they were reading
    atBottomRef.current = true
    revealSentRef.current = true
    setEntries((prev) => [...prev, { id, role: 'user', text, preview: image?.preview }])
    if (image) images.remove()
    setRestoreFailed(false)
    setFailed(false)
    return true
  }

  const submit = () => {
    if (canSend && sendText(draft.trim() === '' ? t('image.defaultQuestion') : draft)) setDraft('')
  }

  // [F1224-674] Only under the newest line, and only for a question without an
  // image: one with an image is already back in the composer.
  const tryAgain = (className: string, index: number, questionId?: number, code?: string) => {
    if (index !== entries.length - 1 || code === 'invalid_text' || code === 'model_refused') return null
    const question = entries.find((e): e is Question => e.role === 'user' && e.id === questionId)
    if (!question || question.preview || question.imageLost) return null // [F1224-791]
    return (
      <TryAgainButton
        className={className}
        disabled={running || status !== 'open' || images.preparing}
        onPress={(byKeyboard) => {
          // null: the draft and an image attached since stay where they are
          if (sendText(question.text, null) && byKeyboard) inputRef.current?.focus()
        }}
      />
    )
  }

  // [F1224-510]
  // [F1224-513] speech that could not be sent is added to the draft, never over it
  const keepText = (text: string) => setDraft((prev) => (prev.trim() === '' ? text : `${prev}\n${text}`))
  // [F1224-521] Speaking during a run stops it, then sends the question it was on
  // together with the new words. A re-answer has no question waiting.
  // [F1224-522] Only transcribed words that are not our own echo get here: noise stops nothing.
  // [F1224-526] A run that cannot be stopped keeps the lock: false, nothing sent.
  const sendHeard = (text: string): boolean => {
    if (!runningRef.current) return sendText(text)
    // [F1224-547] before stopping: an image on its way would make the send fail
    // and leave the first question stopped for nothing
    if (images.peek().status === 'preparing') return false
    // read before stop(), which forgets it
    const pending = pendingRef.current
    const asked = entries.find((e): e is Question => e.role === 'user' && e.id === pending?.id)
    stop(false)
    const joined = asked ? `${asked.text}\n${text}` : text
    // [F1224-547] a newly attached image, else the one of the interrupted question
    return sendText(Array.from(joined).length > MAX_TEXT_RUNES ? text : joined, attached() ?? pending?.image ?? null)
  }
  const voice = useVoiceChat({ channelOpen: status === 'open', running, sendText: sendHeard, keepText })
  useEffect(() => {
    voiceRef.current = voice
  })

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      // [F1224-528] a key still held down is not a second message
      if (!e.repeat) submit()
    }
  }

  // [F1224-541] A paste with text in it (from a document, say) stays a text paste.
  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    const { files } = e.clipboardData
    if (!images.available || files.length === 0 || e.clipboardData.getData('text/plain') !== '') return
    e.preventDefault()
    if (status === 'open') images.attach(files)
  }

  // [F1224-541] A file dropped anywhere on the page is attached; without this the
  // browser leaves the conversation to open it. Dragged text is left alone.
  const { available: imagesAvailable, attach: attachImage } = images
  useEffect(() => {
    if (!imagesAvailable) return
    const filesOf = (e: DragEvent) => (e.dataTransfer?.types.includes('Files') ? e.dataTransfer.files : null)
    const onDragOver = (e: DragEvent) => {
      if (filesOf(e)) e.preventDefault()
    }
    const onDrop = (e: DragEvent) => {
      const files = filesOf(e)
      if (!files) return
      e.preventDefault()
      if (status === 'open') attachImage(files)
    }
    window.addEventListener('dragover', onDragOver)
    window.addEventListener('drop', onDrop)
    return () => {
      window.removeEventListener('dragover', onDragOver)
      window.removeEventListener('drop', onDrop)
    }
  }, [imagesAvailable, attachImage, status])

  // [F1224-670] set outright: smooth scrolling would report "not at the bottom" halfway
  const followNewest = () => {
    const box = logRef.current
    if (box && atBottomRef.current) box.scrollTop = box.scrollHeight
  }
  // [F1224-742] Only after the user's own message: an answer, a re-answer or a
  // version switch never moves the page.
  const afterContentChange = () => {
    followNewest()
    if (!revealSentRef.current) return
    revealSentRef.current = false
    if (logRef.current && composerRef.current) revealAbove(logRef.current, composerRef.current, false)
  }
  useLayoutEffect(afterContentChange, [entries, summary, step, running])

  // [F1224-742] A card that has just arrived is shown, unless the reader has
  // scrolled away from the conversation. The focus stays where it is.
  const onNewCard = (card: HTMLElement) => {
    const log = logRef.current
    const composer = composerRef.current
    if (!log || !composer) return
    const { bottom } = log.getBoundingClientRect()
    if (bottom > 0 && bottom <= window.innerHeight) revealAbove(card, composer, true)
  }

  // [F1224-323] Order: disconnected, error, connecting, waiting for approval, server state.
  const awaitingApproval = !running && (approvals ?? []).some((a) => isActionable(a, now))
  const coreState =
    status === 'degraded' || status === 'lost'
      ? 'DISCONNECTED'
      : failed
        ? 'ERROR'
        : status === 'connecting'
          ? 'PREPARING'
          : status === 'reconnecting'
            ? 'RECONNECTING'
            : awaitingApproval
            ? 'WAITING_APPROVAL'
            : // [F1224-518] only this last step knows about voice
              running
              ? serverState
              : voice.speaking
                ? 'SPEAKING'
                : voice.track !== null && serverState === 'READY'
                  ? 'LISTENING'
                  : serverState

  return (
    // [F1224-741] no room under the page: the composer's own padding is the gap there
    <div className="flex flex-col gap-4 max-w-3xl p-4 pb-0 sm:p-6 sm:pb-0" style={{ color: 'var(--color-text-primary)' }}>
      <div className="flex items-center justify-between gap-3">
        {/* [F1224-745] the focus lands here when the last reminder is answered */}
        <h1 id="presence-heading" tabIndex={-1} className="text-xl font-semibold shrink-0 whitespace-nowrap">
          {t('presence.title')}
        </h1>
        <div className="flex items-center justify-end gap-3 flex-wrap">
          <TodayMeta />
          {/* [F1224-417] */}
          <button
            type="button"
            // [F1224-744] by keyboard only: focusing would pop up a phone's keyboard
            onClick={(e) => {
              if (startNew() && e.detail === 0) inputRef.current?.focus()
            }}
            disabled={status !== 'open'}
            className="rounded-md px-3 min-h-11 text-sm disabled:opacity-50"
            style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
          >
            {t('presence.newConversation')}
          </button>
          <CoreState state={coreState} />
        </div>
      </div>

      <NoticeLine />
      {/* [F1224-286] the three blocks keep their own query state and never gate the conversation */}
      <TodayPanel />

      {restoreFailed && (
        <p role="status" className="text-sm" style={{ color: 'var(--color-text-muted)' }}>
          {t('presence.resumeFailed')}
        </p>
      )}
      {/* [F1224-741] above the conversation: the composer has to be the last element */}
      <PersonaPanel />
      <p className="text-xs" style={{ color: 'var(--color-text-muted)' }}>
        {t('presence.reloadHint')}
      </p>

      <div
        ref={logRef}
        role="log"
        aria-label={t('presence.transcript')}
        // [F1224-670] it scrolls on its own, by keyboard too, so the composer stays in sight
        tabIndex={0}
        onScroll={(e) => {
          const box = e.currentTarget
          atBottomRef.current = box.scrollHeight - box.scrollTop - box.clientHeight < 40
        }}
        // a thumbnail that loads makes the content taller
        onLoadCapture={followNewest}
        // [F1224-742] One height once there is content: a box that grows would push
        // its own newest line under the composer.
        className={`flex flex-col gap-3 overflow-y-auto rounded-md p-4 ${
          entries.length > 0 || summary !== null
            ? 'h-[max(16rem,calc(100dvh-var(--spacing-header)-14rem))]'
            : 'min-h-64'
        }`}
        style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
      >
        {summary !== null && <ConversationSummary payload={summary} />}
        {entries.map((entry, index) => {
          if (entry.role === 'error') {
            return (
              <Fragment key={entry.id}>
                <p className="text-sm" style={{ color: 'var(--color-error)' }}>
                  {t(errorKey(entry.code))}
                </p>
                {tryAgain('self-start -mt-2', index, entry.questionId, entry.code)}
              </Fragment>
            )
          }
          const answer = entry.role === 'assistant' ? entry.versions[entry.selected - 1] : null
          return (
            <Fragment key={entry.id}>
              {/* [F1224-491] */}
              {answer?.toolTimedOut && (
                <p className="self-start text-sm" style={{ color: 'var(--color-warning)' }}>
                  {t('presence.toolTimeout')}
                </p>
              )}
              <div
                data-role={entry.role}
                className={`max-w-[80%] rounded-lg px-3 py-2 text-sm whitespace-pre-wrap break-words ${entry.role === 'user' ? 'self-end' : 'self-start'}`}
                style={{
                  background: entry.role === 'user' ? 'var(--color-bg-hover)' : 'var(--color-bg-input)',
                  border: '1px solid var(--color-border)',
                }}
              >
                <span className="sr-only">{entry.role === 'user' ? t('presence.you') : t('presence.assistant')}: </span>
                {entry.role === 'user' && entry.preview && (
                  <img src={entry.preview} alt={t('image.sentAlt')} className="mb-2 block max-h-24 max-w-full rounded-md" />
                )}
                {entry.role === 'user' && entry.imageLost && (
                  <span className="block text-xs" style={{ color: 'var(--color-text-muted)' }}>
                    {t('image.attachedBefore')}
                  </span>
                )}
                {entry.role === 'user' ? entry.text : answer?.proposal ? t('approvals.chatProposed') : answer?.text}
                {/* [F1224-585] [F1224-588] keyed: nothing of the other version's state stays */}
                {entry.role === 'assistant' && answer?.perception && (
                  <PerceptionDetails key={entry.selected} perception={answer.perception} />
                )}
                {entry.role === 'assistant' && (
                  <ReplyFooter
                    model={answer?.model ?? ''}
                    offerRetry={
                      entry.canReanswer && entry.turnId !== '' && entry.versions.length === 1 && index > lastProposal
                    }
                    retryDisabled={running || status !== 'open'}
                    asking={status === 'open' && askingTurn === entry.turnId}
                    selected={entry.selected}
                    total={entry.versions.length}
                    notice={entry.notice}
                    switchDisabled={status !== 'open'}
                    onRetry={() => askAgain(entry.turnId)}
                    onSelect={(version) => showVersion(entry.turnId, version)}
                  />
                )}
              </div>
              {entry.role === 'user' && entry.unfinished && (
                <p className="self-end -mt-2 text-xs" style={{ color: 'var(--color-text-muted)' }}>
                  {t('presence.unfinished')}
                </p>
              )}
              {entry.role === 'user' && entry.unfinished && tryAgain('self-end -mt-2', index, entry.id)}
              {/* [F1224-505] */}
              {entry.role === 'user' && entry.stopped && (
                <p className="self-end -mt-2 text-xs" style={{ color: 'var(--color-text-muted)' }}>
                  {t('presence.stopped')}
                </p>
              )}
            </Fragment>
          )
        })}
        {running && step !== null && (
          <p className="text-sm" style={{ color: 'var(--color-text-muted)' }}>
            {t('presence.stepLine', { turn: step })}
          </p>
        )}
      </div>

      {/* [F1224-323] between the transcript and the composer */}
      <ApprovalCards onNewCard={onNewCard} />

      {/* [F1224-741] Stays at the bottom of the window. It must remain the last element
          of this page: with anything after it, scrolling to the end takes it off screen. */}
      <div
        ref={composerRef}
        data-composer
        className="flex flex-col gap-2 py-3"
        style={{ position: 'sticky', bottom: 0, zIndex: 10, background: 'var(--color-bg-base)' }}
      >
        {/* [F1224-746] the button goes away once pressed: a keyboard user goes on in
            the message box. Not for pointers: focusing would pop up a phone's keyboard. */}
        <ConnectionLine
          status={status}
          onReconnect={(byKeyboard) => {
            reconnect()
            if (byKeyboard) inputRef.current?.focus()
          }}
        />
        {/* [F1224-747] */}
        <VoiceBar voice={voice} />
        {/* [F1224-540] above the message box: inside it, a phone has no room */}
        <ImageRow images={images} disabled={status !== 'open'} />

        <div className="flex gap-2 items-end">
          <textarea
            ref={inputRef}
            aria-label={t('presence.placeholder')}
            placeholder={t('presence.placeholder')}
            value={draft}
            rows={3}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={onKeyDown}
            onPaste={onPaste}
            aria-invalid={tooLong || undefined}
            aria-describedby={tooLong ? tooLongId : undefined}
            className="flex-1 rounded-md px-3 py-2 text-sm"
            style={{ background: 'var(--color-bg-input)', border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }}
          />
          <VoiceButton voice={voice} channelOpen={status === 'open'} />
          <ComposerAction
            canSend={canSend}
            onSend={submit}
            // [F1224-523] [F1224-524] also while reading, unless there is something to send
            // [F1224-547] an image waiting to go is something to send
            canStop={(running && status === 'open') || (voice.speaking && draft.trim() === '' && images.image === null)}
            onStop={(byKeyboard) => {
              if (runningRef.current) return stop(byKeyboard)
              // [F1224-523] only the sound: an interrupt now would drop the turn on screen
              voice.hush()
              if (byKeyboard) inputRef.current?.focus()
            }}
          />
        </div>
        {/* [F1224-672] Always mounted, so that the sentence is announced when it appears; -mt-2
            cancels the column gap. The count changes per keystroke and is not announced. */}
        <div className="-mt-2 text-sm" style={{ color: 'var(--color-error)' }}>
          <p id={tooLongId} role="status">
            {tooLong ? t('presence.tooLong') : ''}
          </p>
          {tooLong && (
            <span aria-hidden="true">{t('presence.tooLongCount', { count: runeCount.toLocaleString(i18n.language) })}</span>
          )}
        </div>
      </div>
    </div>
  )
}
