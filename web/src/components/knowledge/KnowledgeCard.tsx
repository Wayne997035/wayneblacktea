import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { uiLocale } from '../../utils/locale'
import { ExternalLink } from 'lucide-react'
import type { KnowledgeItem } from '../../types/api'
import { useCreateConceptFromKnowledge } from '../../hooks/useReviews'
import { useUpdateKnowledge } from '../../hooks/useKnowledge'
import { safeHref } from '../../lib/safeHref'

interface KnowledgeCardProps {
  item: KnowledgeItem;
}

// Sources longer than this render as an expand button. Character count is an
// approximation: the DOM is not measured at runtime. 20 full-width characters
// fit on one line in a 375px viewport; at 320px they truncate and the full
// value is only in the title.
const SOURCE_EXPAND_MIN_CHARS = 20

const TYPE_KEYS: Record<KnowledgeItem['type'], string> = {
  article: 'knowledge.types.article',
  til: 'knowledge.types.til',
  bookmark: 'knowledge.types.bookmark',
  zettelkasten: 'knowledge.types.note',
}

function formatDate(dateStr: string): string {
  return new Date(dateStr).toLocaleDateString(uiLocale(), {
    year: 'numeric',
    month: 'short',
    day: 'numeric',
  })
}

interface InteractiveStarRatingProps {
  value: number | null
  itemId: string
}

function InteractiveStarRating({ value, itemId }: InteractiveStarRatingProps) {
  const { t } = useTranslation()
  const [hovered, setHovered] = useState<number | null>(null)
  const [error, setError] = useState(false)
  const updateKnowledge = useUpdateKnowledge()
  // [F1224-757] Opened by pressing the words, for those who cannot hover.
  const [opened, setOpened] = useState(false)
  const firstStarRef = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    if (opened) firstStarRef.current?.focus()
  }, [opened])

  const displayValue = hovered ?? value

  function handleClick(star: number) {
    // Clicking the same star again resets to null
    const newValue = value === star ? null : star
    setError(false)
    updateKnowledge.mutate(
      { id: itemId, learning_value: newValue },
      { onError: () => setError(true) }, // [F0929-51]
    )
  }

  // Rendered from both returns below so a failed mutation stays visible
  // even when the pointer has left and the item was never rated.
  const errorBlock = error && (
    <span role="alert" className="text-caption" style={{ color: 'var(--color-error)' }}>
      {t('knowledge.card.rateError')}
    </span>
  )

  if (value === null && hovered === null && !opened) {
    return (
      <>
        <button
          type="button"
          className="inline-flex items-center text-caption min-h-11 sm:min-h-0 min-w-11 sm:min-w-0"
          style={{ color: 'var(--color-text-muted)', background: 'transparent', border: 'none', padding: 0, cursor: 'pointer' }}
          onMouseEnter={() => setHovered(1)}
          onClick={() => setOpened(true)}
          aria-label={t('knowledge.card.rateAria')}
        >
          {/* [F0925-24] */}
          {t('knowledge.card.rateLabel')}
        </button>
        {errorBlock}
      </>
    )
  }

  return (
    <>
      <span
        aria-label={t('knowledge.card.learningValue', { value: displayValue ?? 0 })}
        className="text-caption inline-flex flex-wrap"
        style={{ cursor: 'pointer' }}
        onMouseLeave={() => setHovered(null)}
      >
        {Array.from({ length: 5 }, (_, i) => {
          const starNum = i + 1
          return (
            <button
              key={i}
              ref={i === 0 ? firstStarRef : undefined}
              type="button"
              aria-label={t('knowledge.card.rateStar', { star: starNum })}
              onClick={() => handleClick(starNum)}
              onMouseEnter={() => setHovered(starNum)}
              className="transition-colors min-h-11 sm:min-h-0 min-w-11 sm:min-w-0"
              style={{
                background: 'transparent',
                border: 'none',
                padding: '0 1px',
                cursor: updateKnowledge.isPending ? 'not-allowed' : 'pointer',
                color:
                  displayValue !== null && i < displayValue
                    ? 'var(--color-warning)'
                    : 'var(--color-text-disabled)',
                fontSize: '0.875rem',
                lineHeight: 1,
              }}
              disabled={updateKnowledge.isPending}
            >
              ★
            </button>
          )
        })}
      </span>
      {errorBlock}
    </>
  )
}

export function KnowledgeCard({ item }: KnowledgeCardProps) {
  const { t } = useTranslation()
  const addToLearning = useCreateConceptFromKnowledge()
  const [added, setAdded] = useState(false)
  const [addError, setAddError] = useState(false)
  // [F0925-22] Guard item.url through the scheme allowlist before it can
  // become a clickable href — see lib/safeHref.ts.
  const href = safeHref(item.url ?? undefined)
  const [sourceExpanded, setSourceExpanded] = useState(false)
  const sourceStyle = {
    background: item.source === 'discord' ? 'var(--color-accent-blue-tint)' : 'var(--color-bg-hover)', // [F0925-25]
    color: item.source === 'discord' ? 'var(--color-accent-blue)' : 'var(--color-text-muted)',
    border: `1px solid ${item.source === 'discord' ? 'var(--color-accent-blue)' : 'var(--color-border)'}`,
  }

  function handleAddToLearning() {
    setAddError(false)
    addToLearning.mutate(
      { knowledge_id: item.id },
      {
        onSuccess: () => {
          setAdded(true)
          setTimeout(() => setAdded(false), 1000)
        },
        onError: () => setAddError(true),
      },
    )
  }

  return (
    <article
      aria-label={item.title}
      className="rounded-lg p-4 min-w-0"
      style={{
        background: 'var(--color-bg-card)',
        border: '1px solid var(--color-border)',
      }}
    >
      {/* Header row */}
      <div className="flex items-start justify-between gap-3 mb-2">
        <div className="flex items-center gap-2 flex-wrap min-w-0">
          <span
            className="text-label rounded px-2 py-0.5 shrink-0"
            style={{
              background: 'var(--color-bg-hover)',
              color: 'var(--color-accent-blue)',
              border: '1px solid var(--color-border)',
            }}
          >
            {t(TYPE_KEYS[item.type])}
          </span>
          <h3
            className="text-card-title truncate"
            style={{ color: 'var(--color-text-primary)' }}
          >
            {item.title}
          </h3>
        </div>
        <span className="text-caption shrink-0" style={{ color: 'var(--color-text-muted)' }}>
          {formatDate(item.created_at)}
        </span>
      </div>

      {/* Content */}
      <p
        className="text-body-sm mb-3"
        style={{
          color: 'var(--color-text-muted)',
          display: '-webkit-box',
          WebkitLineClamp: 3,
          WebkitBoxOrient: 'vertical',
          overflow: 'hidden',
        }}
      >
        {item.content}
      </p>

      {/* Footer row */}
      <div className="flex items-center justify-between gap-2 flex-wrap">
        <div className="flex items-center gap-2 flex-wrap min-w-0">
          {/* Source badge — [PR230 QA-R2-01] POST /api/knowledge does not bound
              source, so clip it to one line like the title (min-w-0 up the
              chain) and keep the full value in the title attribute. */}
          {/* [F1213-22] Over SOURCE_EXPAND_MIN_CHARS the badge is a toggle so
              keyboard/touch users can read the full text; shorter stays a span.
              Expanded, the pill radius would cut into multi-line text. */}
          {item.source.length > SOURCE_EXPAND_MIN_CHARS ? (
            <button
              type="button"
              aria-expanded={sourceExpanded}
              onClick={() => setSourceExpanded((v) => !v)}
              className={`text-label px-2 py-0.5 max-w-full text-left min-h-11 sm:min-h-0 ${
                sourceExpanded ? 'rounded-lg whitespace-normal break-words' : 'rounded-full truncate'
              }`}
              title={item.source}
              style={{ ...sourceStyle, cursor: 'pointer' }}
            >
              {item.source}
            </button>
          ) : (
            <span
              className="text-label rounded-full px-2 py-0.5 truncate max-w-full"
              title={item.source}
              style={sourceStyle}
            >
              {item.source}
            </span>
          )}

          {/* Tags — [F1213-21] a tag can be 50 unbroken characters: clip it to
              one line and keep the full value in the title attribute. */}
          {item.tags.map((tag) => (
            <span
              key={tag}
              className="text-label rounded-full px-2 py-0.5 truncate max-w-full"
              title={`#${tag}`}
              style={{
                background: 'var(--color-bg-hover)',
                color: 'var(--color-text-muted)',
                border: '1px solid var(--color-border)',
              }}
            >
              #{tag}
            </span>
          ))}
        </div>

        <div className="flex items-center gap-3 flex-wrap">
          {/* Interactive learning value stars */}
          <InteractiveStarRating value={item.learning_value} itemId={item.id} />

          {/* Add to learning button — [F0925-24] */}
          <button
            type="button"
            onClick={handleAddToLearning}
            disabled={addToLearning.isPending || added}
            aria-label={t('knowledge.card.addToLearningAria', { title: item.title })}
            className="text-label rounded px-2 py-0.5 transition-opacity min-h-11 sm:min-h-7"
            style={{
              // [F0925-25]
              background: added ? 'var(--color-accent-green-bg)' : 'var(--color-bg-hover)',
              color: added ? 'var(--color-accent-green)' : 'var(--color-accent-blue)',
              border: `1px solid ${added ? 'var(--color-accent-green)' : 'var(--color-accent-blue)'}`,
              cursor: addToLearning.isPending || added ? 'not-allowed' : 'pointer',
              opacity: addToLearning.isPending ? 0.5 : 1,
              whiteSpace: 'nowrap',
            }}
          >
            {added
              ? t('knowledge.card.addedToLearning')
              : addToLearning.isPending
                ? t('knowledge.card.addingToLearning')
                : t('knowledge.card.addToLearning')}
          </button>

          {addError && (
            <span role="alert" className="text-caption" style={{ color: 'var(--color-error)' }}>
              {t('knowledge.card.addToLearningError')}
            </span>
          )}

          {/* URL link — [F0925-22] non-allowlisted schemes render inert */}
          {item.url !== null && (
            href === '#' ? (
              <span
                aria-label={t('knowledge.card.openLink', { title: item.title })}
                className="transition-colors"
                style={{ color: 'var(--color-text-disabled)' }}
              >
                <ExternalLink size={14} aria-hidden="true" />
              </span>
            ) : (
              <a
                href={href}
                target="_blank"
                rel="noopener noreferrer"
                aria-label={t('knowledge.card.openLink', { title: item.title })}
                className="inline-flex items-center justify-center transition-colors min-h-11 sm:min-h-0 min-w-11 sm:min-w-0"
                style={{ color: 'var(--color-accent-blue)' }}
              >
                <ExternalLink size={14} aria-hidden="true" />
              </a>
            )
          )}
        </div>
      </div>
    </article>
  )
}
