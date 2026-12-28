import { useTranslation } from 'react-i18next'
import { NOTICE_KINDS, useMuteActions, useMutes } from '../../hooks/useAttention'
import { useRefocusWhenDone } from '../../hooks/useRefocusWhenDone'

// [F1224-488] The reminder switch and the kinds turned off. It shows what the
// server holds; when that cannot be read it offers nothing to press.

const mutedStyle = { color: 'var(--color-text-muted)' }
const textStyle = { color: 'var(--color-text-primary)' }

export function NoticeSettings() {
  const { t } = useTranslation()
  const { data: mutes, isPending, isError } = useMutes()
  const { busy, failed, put, remove } = useMuteActions()
  const pressed = useRefocusWhenDone(busy, 'notice-settings')

  const muted = new Set(mutes?.map((m) => m.key))
  const closed = NOTICE_KINDS.filter((kind) => muted.has(`kind:${kind}`))

  return (
    <section
      className="rounded-md p-4 mb-6"
      style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
      aria-labelledby="notice-settings"
    >
      <h2 id="notice-settings" tabIndex={-1} className="text-body-sm mb-2" style={textStyle}>
        {t('notice.settings.title')}
      </h2>

      {isPending ? (
        <p className="text-body-sm" style={mutedStyle}>
          {t('common.loading')}
        </p>
      ) : isError ? (
        <p className="text-body-sm" style={{ color: 'var(--color-error)' }}>
          {t('notice.settings.unavailable')}
        </p>
      ) : (
        <>
          <label className="flex items-center gap-2 min-h-11 text-body-sm" style={textStyle}>
            <input
              type="checkbox"
              checked={!muted.has('all')}
              disabled={busy}
              onChange={(e) => {
                pressed(e.currentTarget)
                if (e.target.checked) remove('all')
                else put('all', 'forever')
              }}
            />
            {t('notice.settings.enabled')}
          </label>
          <p className="text-body-sm" style={mutedStyle}>
            {t('notice.settings.hint')}
          </p>

          <h3 className="text-body-sm mt-3 mb-1" style={textStyle}>
            {t('notice.settings.closedTitle')}
          </h3>
          {closed.length === 0 ? (
            <p className="text-body-sm" style={mutedStyle}>
              {t('notice.settings.noneClosed')}
            </p>
          ) : (
            <ul>
              {closed.map((kind) => (
                <li
                  key={kind}
                  className="flex flex-wrap items-center justify-between gap-3 py-2"
                  style={{ borderTop: '1px solid var(--color-border)' }}
                >
                  <span className="min-w-0 break-words text-body-sm" style={textStyle}>
                    {t(`notice.kind.${kind}`)}
                  </span>
                  <button
                    type="button"
                    className="rounded-md px-4 min-h-11 text-body-sm disabled:opacity-50"
                    style={{ border: '1px solid var(--color-border)', ...textStyle }}
                    aria-label={t('notice.settings.reopenLabel', { kind: t(`notice.kind.${kind}`) })}
                    disabled={busy}
                    onClick={(e) => {
                      pressed(e.currentTarget)
                      remove(`kind:${kind}`)
                    }}
                  >
                    {t('notice.settings.reopen')}
                  </button>
                </li>
              ))}
            </ul>
          )}

          {failed && (
            <p role="alert" className="text-body-sm mt-2" style={{ color: 'var(--color-error)' }}>
              {t('notice.settings.actionFailed')}
            </p>
          )}
        </>
      )}
    </section>
  )
}
