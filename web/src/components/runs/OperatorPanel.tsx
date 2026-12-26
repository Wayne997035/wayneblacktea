import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { useOperatorControls, useOperators } from '../../hooks/useOperators'
import { OperatorCard } from './OperatorCard'
import { spentText } from './operatorText'

// [F1224-611] The background operators, above the run history.
export function OperatorPanel() {
  const { t } = useTranslation()
  const headingId = useId()
  const { data } = useOperators()
  const { sending, errors, send } = useOperatorControls()

  return (
    <section aria-labelledby={headingId} className="flex flex-col gap-3 min-w-0">
      <h2 id={headingId} className="text-section min-w-0 break-words">
        {t('operators.title')}
      </h2>
      <p className="text-body-sm min-w-0 break-words" style={{ color: 'var(--color-text-muted)' }}>
        {t('operators.hint')}
      </p>
      {data && (
        <>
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
