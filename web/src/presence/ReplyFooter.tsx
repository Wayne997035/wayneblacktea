import { useEffect, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import type { AnswerVersion } from '../types/presence'

// Line under a reply (GTD:9b43a8fd): which model answered, the re-answer button,
// the version switch, and what happened to the last re-answer. The model id is a
// server string and is only ever rendered as a React text node.

export type ReanswerNotice =
  | 'refused'
  | 'failed'
  | 'unavailable'
  | 'busy'
  // [F1224-548]
  | 'imageExpired'
  | 'imageDailyLimit'
  // [F1224-673]
  | 'tooFast'

interface ReplyFooterProps {
  /** Model id of the answer on screen; "" when the server did not say. */
  model: string
  offerRetry: boolean
  retryDisabled: boolean
  asking: boolean
  selected: AnswerVersion
  total: number
  notice: ReanswerNotice | null
  /** [F1224-416] Both version buttons off, while the channel is not open. */
  switchDisabled?: boolean
  onRetry: () => void
  onSelect: (version: AnswerVersion) => void
}

// [F1224-360] Plain returns: these are product names, not translatable copy.
function modelName(model: string): string {
  if (model.startsWith('claude-haiku')) return 'Haiku'
  if (model.startsWith('claude-sonnet')) return 'Sonnet'
  return model.slice(model.lastIndexOf('/') + 1)
}

const mutedStyle = { color: 'var(--color-text-muted)' }
const buttonStyle = { color: 'var(--color-accent-blue)', border: '1px solid var(--color-border)' }
const buttonClass = 'rounded-md px-3 min-h-11 min-w-11 disabled:opacity-50'
// [F1224-744] `disabled` would drop the focus of the button just pressed
const switchClass = `${buttonClass} aria-disabled:opacity-50`

/** [F1224-674] Sends a question that got no answer once more. byKeyboard: not by pointer. */
export function TryAgainButton(props: {
  className: string
  disabled: boolean
  onPress: (byKeyboard: boolean) => void
}) {
  const { t } = useTranslation()
  return (
    <button
      type="button"
      onClick={(e) => props.onPress(e.detail === 0)}
      disabled={props.disabled}
      className={`${buttonClass} text-xs ${props.className}`}
      style={buttonStyle}
    >
      {t('presence.tryAgain')}
    </button>
  )
}

export function ReplyFooter(props: ReplyFooterProps) {
  const { model, offerRetry, retryDisabled, asking, selected, total, notice, onRetry, onSelect } = props
  const { switchDisabled = false } = props
  const { t } = useTranslation()
  const retryRef = useRef<HTMLButtonElement>(null)
  const previousRef = useRef<HTMLButtonElement>(null)
  const pressedRef = useRef(false)
  const wasAsking = useRef(asking)

  // [F1224-744] The re-answer button was disabled meanwhile, and is gone after a
  // success. If that left the focus nowhere, it goes to what replaced it.
  useEffect(() => {
    const finished = wasAsking.current && !asking
    wasAsking.current = asking
    if (!finished || !pressedRef.current) return
    pressedRef.current = false
    if (document.activeElement === document.body) {
      ;(retryRef.current ?? previousRef.current)?.focus({ preventScroll: true })
    }
  }, [asking])

  // [F1224-360] nothing to say (an old server): the bubble looks as before
  if (model === '' && !offerRetry && !asking && total < 2 && notice === null) return null

  return (
    <div className="mt-2 flex flex-wrap items-center gap-3 text-xs whitespace-normal">
      {model !== '' && <span style={mutedStyle}>{modelName(model)}</span>}
      {offerRetry && (
        <button
          ref={retryRef}
          type="button"
          onClick={() => {
            pressedRef.current = true
            onRetry()
          }}
          disabled={retryDisabled}
          className={buttonClass}
          style={buttonStyle}
        >
          {t('presence.reanswer.button')}
        </button>
      )}
      {/* [F1224-362] */}
      {total > 1 && (
        <span className="flex items-center gap-1">
          <button
            ref={previousRef}
            type="button"
            aria-label={t('presence.reanswer.previous')}
            onClick={() => {
              if (selected !== 1) onSelect(1)
            }}
            disabled={switchDisabled}
            aria-disabled={selected === 1 || undefined}
            className={switchClass}
            style={buttonStyle}
          >
            ‹
          </button>
          <span>
            {selected} / {total}
          </span>
          <button
            type="button"
            aria-label={t('presence.reanswer.next')}
            onClick={() => {
              if (selected !== 2) onSelect(2)
            }}
            disabled={switchDisabled}
            aria-disabled={selected === 2 || undefined}
            className={switchClass}
            style={buttonStyle}
          >
            ›
          </button>
        </span>
      )}
      {asking && (
        <p role="status" style={mutedStyle}>
          {t('presence.reanswer.asking')}
        </p>
      )}
      {/* [F1224-363] local copy only, never the server's error text */}
      {notice !== null && (
        <p role="status" style={{ color: 'var(--color-error)' }}>
          {t(`presence.reanswer.${notice}`)}
        </p>
      )}
    </div>
  )
}
