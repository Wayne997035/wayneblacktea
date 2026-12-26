import { useTranslation } from 'react-i18next'
import { uiLocale } from '../utils/locale'

// [F1224-415] What the server kept of a resumed conversation. The payload is
// narrowed field by field and anything of another shape is skipped. Every server
// string is rendered as a React text node only.

interface SummaryTurn {
  user: string
  assistant: string
  proposal: boolean
  /** [F1224-548] the question had an image; the image itself is not kept */
  image: boolean
}

type RunStatus = 'completed' | 'failed' | 'cancelled'

interface RecentRun {
  status: RunStatus
  finishedAt: Date
}

const asRecord = (value: unknown): Record<string, unknown> =>
  typeof value === 'object' && value !== null ? (value as Record<string, unknown>) : {}
const asList = (value: unknown): unknown[] => (Array.isArray(value) ? value : [])
const asString = (value: unknown): string => (typeof value === 'string' ? value : '')
const isRunStatus = (value: unknown): value is RunStatus =>
  value === 'completed' || value === 'failed' || value === 'cancelled'

function toTurns(value: unknown): SummaryTurn[] {
  return asList(value)
    .map((item) => {
      const raw = asRecord(item)
      return {
        user: asString(raw.user),
        assistant: asString(raw.assistant),
        proposal: raw.proposal === true,
        image: raw.image === true,
      }
    })
    .filter((turn) => turn.user !== '' || turn.assistant !== '' || turn.proposal || turn.image)
}

function toRuns(value: unknown): RecentRun[] {
  return asList(value).flatMap((item) => {
    const { status, finished_at: at } = asRecord(item)
    const finishedAt = new Date(asString(at))
    return isRunStatus(status) && !Number.isNaN(finishedAt.getTime()) ? [{ status, finishedAt }] : []
  })
}

const bubbleClass = 'max-w-[80%] rounded-lg px-3 py-2 text-sm whitespace-pre-wrap break-words'
const mutedStyle = { color: 'var(--color-text-muted)' }

interface ConversationSummaryProps {
  /** Payload of the `context.updated` frame. */
  payload: Record<string, unknown>
}

export function ConversationSummary({ payload }: ConversationSummaryProps) {
  const { t } = useTranslation()
  const turns = toTurns(payload.summary)
  const runs = toRuns(payload.recent_runs)

  return (
    <div className="flex flex-col gap-3">
      <p className="text-xs" style={mutedStyle}>
        {t('presence.summaryTitle')}
      </p>
      {turns.map((turn, index) => (
        <div key={index} className="flex flex-col gap-3">
          {(turn.user !== '' || turn.image) && (
            <div
              data-role="user"
              className={`${bubbleClass} self-end`}
              style={{ background: 'var(--color-bg-hover)', border: '1px solid var(--color-border)' }}
            >
              <span className="sr-only">{t('presence.you')}: </span>
              {/* [F1224-548] */}
              {turn.image && (
                <span className="block text-xs" style={mutedStyle}>
                  {t('image.attachedBefore')}
                </span>
              )}
              {turn.user}
            </div>
          )}
          {turn.assistant !== '' && (
            <div
              data-role="assistant"
              className={`${bubbleClass} self-start`}
              style={{ background: 'var(--color-bg-input)', border: '1px solid var(--color-border)' }}
            >
              <span className="sr-only">{t('presence.assistant')}: </span>
              {turn.assistant}
            </div>
          )}
          {turn.proposal && (
            <p className="text-sm self-start" style={mutedStyle}>
              {t('presence.summaryProposal')}
            </p>
          )}
        </div>
      ))}
      {runs.length > 0 && (
        <div className="text-xs" style={mutedStyle}>
          <p>{t('presence.recentRuns')}</p>
          <ul>
            {runs.map((run, index) => (
              <li key={index}>
                {t(`presence.runStatus.${run.status}`)} · {run.finishedAt.toLocaleString(uiLocale())}
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  )
}
