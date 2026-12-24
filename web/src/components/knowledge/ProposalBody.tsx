import { useState } from 'react'
import { useTranslation } from 'react-i18next'

interface ProposalBodyProps {
  text: string
  /** Spacing from the surrounding card */
  className?: string
}

// [F1224-336] Three lines on a narrow phone card hold about this many Chinese characters.
const CLAMP_SAFE_LENGTH = 36

const CLAMPED = {
  display: '-webkit-box',
  WebkitLineClamp: 3,
  WebkitBoxOrient: 'vertical',
  overflow: 'hidden',
} as const

export function ProposalBody({ text, className }: ProposalBodyProps) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)

  if (!text) return null
  // Array.from counts characters, not UTF-16 units.
  const expandable = Array.from(text).length > CLAMP_SAFE_LENGTH || text.includes('\n')

  return (
    <div className={className}>
      <p
        className="text-body-sm whitespace-pre-line break-words"
        style={{ color: 'var(--color-text-muted)', ...(expanded ? {} : CLAMPED) }}
      >
        {text}
      </p>
      {expandable && (
        <button
          type="button"
          onClick={() => setExpanded((v) => !v)}
          aria-expanded={expanded}
          className="inline-flex items-center min-h-11 min-w-11 text-body-sm"
          style={{
            color: 'var(--color-accent-blue)',
            background: 'transparent',
            border: 'none',
            padding: 0,
            cursor: 'pointer',
          }}
        >
          {t(expanded ? 'proposals.showLess' : 'proposals.showMore')}
        </button>
      )}
    </div>
  )
}
