import { useState } from 'react'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { Link } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { useRefetchTodayOnFocus, useToday } from '../hooks/useToday'
import type { TodayBlock, TodayWaitingItem } from '../types/api'

// [F1224-285] "Doing / waiting on you / done today" above the conversation.
// Titles are text other people wrote: React text nodes only, and links go to
// fixed paths that never come from the data.

const VISIBLE = 5

const SETUP_IDS: ReadonlySet<string> = new Set(['conversation_unconfigured', 'llm_down', 'discord_degraded'])

const mutedStyle = { color: 'var(--color-text-muted)' }

interface Row {
  id: string
  title: string
  stale?: boolean
  kind?: TodayWaitingItem['kind']
}

interface BlockViewProps {
  id: string
  heading: string
  accent: string
  loading: boolean
  /** Undefined when the request failed. */
  block: TodayBlock<Row> | undefined
}

/** Anything that is not a readable list is "unavailable", never "empty". */
function readable(block: TodayBlock<Row> | undefined): TodayBlock<Row> | null {
  return block && !block.error && Array.isArray(block.items) ? block : null
}

/** [F1224-288] The server stops reading at its cap, so a truncated total is only a floor. */
function totalText(block: TodayBlock<Row>): string {
  return `${block.total}${block.truncated ? '+' : ''}`
}

function ItemText({ row }: { row: Row }) {
  const { t } = useTranslation()
  if (row.kind === 'setup') {
    return <span>{SETUP_IDS.has(row.id) ? t(`today.setup.${row.id}`) : row.title}</span>
  }
  return (
    // [F1224-749] a touch target of 44
    <Link to={row.kind === 'proposal' ? '/proposals' : '/gtd'} className="inline-flex items-center min-h-11 min-w-0 [overflow-wrap:anywhere] hover:underline">
      {row.title}
    </Link>
  )
}

function BlockView({ id, heading, accent, loading, block }: BlockViewProps) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)

  const data = readable(block)
  const shown = data ? (expanded ? data.items : data.items.slice(0, VISIBLE)) : []
  const rest = data ? data.total - shown.length : 0

  return (
    <section
      aria-labelledby={id}
      className="rounded-md p-3 min-w-0"
      style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
    >
      <h2 id={id} className="flex items-center justify-between gap-2 text-body-sm font-semibold mb-2">
        <span>{heading}</span>
        {data && <span style={{ color: accent }}> {totalText(data)}</span>}
      </h2>

      {loading ? (
        <p className="text-body-sm" style={mutedStyle}>
          {t('common.loading')}
        </p>
      ) : !data ? (
        <p className="text-body-sm" style={{ color: 'var(--color-error)' }}>
          {t('today.unavailable')}
        </p>
      ) : data.items.length === 0 ? (
        <p className="text-body-sm" style={mutedStyle}>
          {t('today.empty')}
        </p>
      ) : (
        <ul className="text-body-sm">
          {shown.map((row) => (
            <li
              key={`${row.kind ?? ''}:${row.id}`}
              // [F1224-749] two columns, so that a long title wraps beside its label
              className={`py-1 break-words ${row.kind ? 'grid grid-cols-[auto_minmax(0,1fr)] items-baseline' : ''}`}
              style={{ borderTop: '1px solid var(--color-border)' }}
            >
              {row.kind && (
                <span className="mr-1" style={mutedStyle}>
                  {t(`today.kind.${row.kind}`)}
                </span>
              )}
              <ItemText row={row} />
              {row.stale && (
                <span
                  className="ml-1 inline-block col-start-2 justify-self-start rounded px-1 text-caption"
                  style={{ color: 'var(--color-warning)', border: '1px solid var(--color-warning)' }}
                >
                  {t('today.stale')}
                </span>
              )}
            </li>
          ))}
        </ul>
      )}

      {rest > 0 && (
        <p className="text-caption mt-1" style={mutedStyle}>
          {t(data?.truncated ? 'today.moreAtLeast' : 'today.more', { count: rest })}
        </p>
      )}

      {data && data.items.length > VISIBLE && (
        <button
          type="button"
          className="min-h-11 w-full text-body-sm"
          style={{ color: 'var(--color-accent-blue)' }}
          aria-expanded={expanded}
          aria-label={t(expanded ? 'today.collapseLabel' : 'today.expandLabel', { block: heading })}
          onClick={() => setExpanded((v) => !v)}
        >
          {t(expanded ? 'today.collapse' : 'today.expand')}
        </button>
      )}
    </section>
  )
}

export function TodayPanel() {
  const { t } = useTranslation()
  const { data, isPending, isError } = useToday()
  useRefetchTodayOnFocus()
  const today = isError ? undefined : data
  const [open, setOpen] = useState(false)
  const Chevron = open ? ChevronDown : ChevronRight

  const blocks = [
    { id: 'today-doing', heading: t('today.doing'), accent: 'var(--color-accent-blue)', block: today?.doing },
    { id: 'today-waiting', heading: t('today.waiting'), accent: 'var(--color-warning)', block: today?.waiting },
    { id: 'today-done', heading: t('today.doneToday'), accent: 'var(--color-success)', block: today?.done_today },
  ]
  const count = (block: TodayBlock<Row> | undefined) => {
    const list = readable(block)
    return list ? totalText(list) : isPending ? '…' : '—'
  }

  return (
    <div>
      {/* [F1224-775] One line on a phone, so that the conversation is on the first screen. */}
      <button
        type="button"
        className="min-[801px]:hidden flex w-full items-center justify-between gap-2 min-h-11 rounded-md px-3 py-2 text-body-sm text-left"
        style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
        aria-expanded={open}
        aria-controls="today-blocks"
        onClick={() => setOpen((v) => !v)}
      >
        <span>
          {isError // [F1224-781]
            ? `${blocks.map((b) => b.heading).join(' · ')} — ${t('today.unavailable')}`
            : blocks.map((b) => `${b.heading} ${count(b.block)}`).join(' · ')}
        </span>
        <Chevron size={16} aria-hidden="true" className="shrink-0" />
      </button>
      <div
        id="today-blocks"
        className={`${open ? 'grid mt-3' : 'hidden'} min-[801px]:grid min-[801px]:mt-0 grid-cols-1 min-[801px]:grid-cols-3 gap-3 items-start`}
      >
        {blocks.map((b) => (
          <BlockView key={b.id} {...b} loading={isPending} />
        ))}
      </div>
    </div>
  )
}

/** Running server version and the time of the data, for the page header. */
export function TodayMeta() {
  const { t, i18n } = useTranslation()
  const { data, isError } = useToday()
  if (isError || !data?.version) return null

  const at = new Date(data.generated_at)
  const time = Number.isNaN(at.getTime())
    ? '—'
    : new Intl.DateTimeFormat(i18n.language, { timeStyle: 'short' }).format(at)

  return (
    <span className="text-caption" style={mutedStyle}>
      {t('today.meta', { version: data.version.version, time })}
    </span>
  )
}
