import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { LoadingSkeleton } from '../ui/LoadingSkeleton'
import { useOperatorControls, useOperators } from '../../hooks/useOperators'
import { OperatorCard } from './OperatorCard'
import { spentText } from './operatorText'

// [F1224-616] Local wording only: the server's error text is never shown.
function Failure({ messageKey, onRetry }: { messageKey: string; onRetry: () => void }) {
  const { t } = useTranslation()
  return (
    <div
      className="rounded-md p-3 min-w-0 flex flex-wrap items-center justify-between gap-2 text-body-sm"
      style={{ background: 'var(--color-error-bg)', border: '1px solid var(--color-error)', color: 'var(--color-error)' }}
      role="alert"
    >
      <span className="min-w-0 break-words">{t(messageKey)}</span>
      <button
        type="button"
        onClick={onRetry}
        className="rounded-md px-3 min-h-11"
        style={{ border: '1px solid var(--color-error)' }}
      >
        {t('common.retry')}
      </button>
    </div>
  )
}

// [F1224-611] The background operators, above the run history.
export function OperatorPanel() {
  const { t } = useTranslation()
  const headingId = useId()
  const { data, isPending, isRefetchError, refetch } = useOperators()
  const { sending, errors, send } = useOperatorControls()

  return (
    <section aria-labelledby={headingId} className="flex flex-col gap-3 min-w-0">
      <h2 id={headingId} className="text-section min-w-0 break-words">
        {t('operators.title')}
      </h2>
      <p className="text-body-sm min-w-0 break-words" style={{ color: 'var(--color-text-muted)' }}>
        {t('operators.hint')}
      </p>
      {/* [F1224-616] What was read stays on screen through a later failure. */}
      {isPending ? (
        Array.from({ length: 2 }, (_, i) => <LoadingSkeleton key={i} className="h-24 w-full" />)
      ) : !data ? (
        <Failure messageKey="operators.loadFailed" onRetry={() => void refetch()} />
      ) : (
        <>
          {isRefetchError && <Failure messageKey="operators.refreshFailed" onRetry={() => void refetch()} />}
          <p className="text-body-sm min-w-0 break-words">
            {t('operators.today', {
              spent: spentText(data.daily_spent_micro_usd),
              limit: spentText(data.daily_limit_micro_usd),
            })}
          </p>
          <ul className="flex flex-col gap-3 min-w-0">
            {data.operators.map((operator) => (
              <li key={operator.key} className="min-w-0">
                <OperatorCard
                  operator={operator}
                  busy={sending.has(operator.key)}
                  error={errors[operator.key]}
                  onSend={(action) => void send(operator.key, action)}
                />
              </li>
            ))}
          </ul>
        </>
      )}
    </section>
  )
}
