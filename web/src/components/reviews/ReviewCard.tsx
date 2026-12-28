import { useState } from 'react'
import i18n from 'i18next'
import { useTranslation } from 'react-i18next'
import { uiLocale } from '../../utils/locale'
import type { DueReview } from '../../types/api'
import { useSubmitReview } from '../../hooks/useReviews'
import { focusIfLost, neighbourCard } from '../../utils/focusIfLost'

interface ReviewCardProps {
  review: DueReview
}

interface RatingButton {
  rating: 1 | 2 | 3 | 4
  labelKey: string
  color: string
}

// [F0925-25] [F1224-750] Fills made for white text.
const RATING_BUTTONS: RatingButton[] = [
  { rating: 1, labelKey: 'reviews.ratings.again', color: 'var(--color-rating-again)' },
  { rating: 2, labelKey: 'reviews.ratings.hard',  color: 'var(--color-rating-hard)' },
  { rating: 3, labelKey: 'reviews.ratings.good',  color: 'var(--color-rating-good)' },
  { rating: 4, labelKey: 'reviews.ratings.easy',  color: 'var(--color-rating-easy)' },
]

function formatDueDate(iso: string): string {
  const date = new Date(iso)
  const now = new Date()
  const diffMs = now.getTime() - date.getTime()
  const diffDays = Math.floor(diffMs / (1000 * 60 * 60 * 24))

  // [F1224-163]
  if (diffDays < 0) return date.toLocaleDateString(uiLocale())
  if (diffDays === 0) return i18n.t('common.today')
  if (diffDays === 1) return i18n.t('common.yesterday')
  return new Intl.RelativeTimeFormat(uiLocale(), { numeric: 'always', style: 'narrow' }).format(-diffDays, 'day')
}

function estimateNextDays(rating: 1 | 2 | 3 | 4, reviewCount: number): number {
  switch (rating) {
    case 1: return 1
    case 2: return 3
    case 3: return Math.max(7, reviewCount * 3)
    case 4: return Math.max(14, reviewCount * 5)
  }
}

export function ReviewCard({ review }: ReviewCardProps) {
  const { t } = useTranslation()
  const { mutate: submitReview, isPending, variables } = useSubmitReview()
  const [rated, setRated] = useState<{ nextDays: number } | null>(null)
  const [error, setError] = useState(false)

  const isPendingForThis = isPending && variables?.scheduleId === review.schedule_id

  // [F0925-20] "已記錄" must only render after the backend confirms the
  // write — setRated moves into onSuccess so a failed submit stays on the
  // rating buttons with a visible, retryable error instead of a false
  // success state.
  function handleRating(rating: 1 | 2 | 3 | 4, button: HTMLButtonElement) {
    setError(false)
    // [F1224-754] Found now: once rated, this card is no longer one of the list's cards.
    const card = button.closest('article')
    const next = neighbourCard(card?.parentElement, card)
    submitReview(
      {
        scheduleId: review.schedule_id,
        rating,
        stability: review.stability,
        difficulty: review.difficulty,
        review_count: review.review_count,
      },
      {
        onSuccess: () => {
          setRated({ nextDays: estimateNextDays(rating, review.review_count) })
          focusIfLost(() => (next?.isConnected ? next : document.getElementById('reviews-heading')))
        },
        onError: () => {
          setError(true)
          focusIfLost(() => button)
        },
      },
    )
  }

  if (rated) {
    return (
      <div
        style={{
          background: 'var(--color-bg-card)',
          border: '1px solid var(--color-accent-green)', // [F0925-25]
          borderRadius: '8px',
          padding: '16px',
          display: 'flex',
          alignItems: 'center',
          gap: '8px',
        }}
        role="status"
        aria-live="polite"
      >
        {/* [F0925-24] */}
        <span style={{ color: 'var(--color-accent-green)', fontWeight: 600 }}>✓ {t('reviews.card.recorded')}</span> {/* [F0925-25] */}
        <span style={{ color: 'var(--color-text-muted)' }}>
          · {t('reviews.card.nextReviewIn', { days: rated.nextDays })}
        </span>
      </div>
    )
  }

  return (
    <article
      tabIndex={-1}
      className="rounded-lg p-4 flex flex-col gap-3"
      style={{
        background: 'var(--color-bg-card)',
        border: '1px solid var(--color-border)',
      }}
    >
      {/* Header row */}
      <div className="flex items-start gap-2">
        <h3
          className="text-card-title flex-1 min-w-0 truncate"
          style={{ color: 'var(--color-text-primary)' }}
          title={review.title}
        >
          {review.title}
        </h3>
        <div className="flex items-center gap-2 shrink-0">
          <span
            className="text-caption whitespace-nowrap"
            style={{ color: 'var(--color-text-muted)' }}
          >
            {formatDueDate(review.due_date)}
          </span>
          <span
            className="text-label rounded-full px-2 py-0.5 whitespace-nowrap"
            style={{
              background: 'var(--color-bg-hover)',
              color: 'var(--color-text-muted)',
              border: '1px solid var(--color-border)',
            }}
          >
            {t('reviews.reviewCount', { count: review.review_count })}
          </span>
        </div>
      </div>

      {/* Content */}
      <p
        className="text-body overflow-hidden"
        style={{
          color: 'var(--color-text-muted)',
          display: '-webkit-box',
          WebkitLineClamp: 3,
          WebkitBoxOrient: 'vertical',
          wordBreak: 'break-word',
        }}
      >
        {review.content}
      </p>

      {/* Rating buttons */}
      <div className="grid grid-cols-4 gap-2">
        {RATING_BUTTONS.map(({ rating, labelKey, color }) => (
          <button
            key={rating}
            type="button"
            onClick={(e) => handleRating(rating, e.currentTarget)}
            disabled={isPendingForThis}
            aria-label={t(labelKey)}
            className="flex items-center justify-center rounded-lg font-semibold transition-opacity active:scale-95"
            style={{
              minHeight: '44px',
              fontSize: 'var(--text-body-sm, 0.8125rem)',
              fontWeight: 600,
              color: 'var(--color-white)', // [F0925-25]
              background: color,
              border: 'none',
              borderRadius: '8px',
              flex: 1,
              cursor: isPendingForThis ? 'not-allowed' : 'pointer',
              opacity: isPendingForThis ? 0.45 : 1,
              transition: 'opacity 150ms ease, transform 100ms ease',
            }}
          >
            {t(labelKey)}
          </button>
        ))}
      </div>

      {/* [F0925-20] Visible, retryable error when the API rejects the rating */}
      {error && (
        <p role="alert" className="text-body-sm" style={{ color: 'var(--color-error)' }}>
          {t('reviews.submitError')}
        </p>
      )}
    </article>
  )
}
