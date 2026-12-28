import { useTranslation } from 'react-i18next'
import { useRefocusWhenDone } from '../../hooks/useRefocusWhenDone'
import { useRevokeSession, useSessions, useSignOut } from '../../hooks/useSessions'
import { describeUserAgent } from '../../utils/userAgent'
import type { WebSession } from '../../types/api'

// [F1224-283] Signed-in devices. The user agent is text someone else chose:
// render it only as a React text node.

const buttonClass = 'rounded-md px-4 min-h-11 text-body-sm disabled:opacity-50'
const buttonStyle = { border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }
const mutedStyle = { color: 'var(--color-text-muted)' }

export function SignedInDevices() {
  const { t, i18n } = useTranslation()
  const { data: sessions, isPending, isError } = useSessions()
  const revoke = useRevokeSession()
  const signOut = useSignOut()
  const pressed = useRefocusWhenDone(revoke.isPending || signOut.isPending, 'signed-in-devices')

  const dates = new Intl.DateTimeFormat(i18n.language, { dateStyle: 'medium' })
  const formatDate = (iso: string) => {
    const date = new Date(iso)
    return Number.isNaN(date.getTime()) ? '—' : dates.format(date)
  }
  const deviceName = (s: WebSession) => describeUserAgent(s.user_agent) || t('devices.unknownDevice')

  const onRevoke = (s: WebSession, button: HTMLElement) => {
    if (!window.confirm(t('devices.confirmRevoke', { device: deviceName(s) }))) return
    pressed(button)
    revoke.mutate(s.id)
  }

  return (
    <section
      className="rounded-md p-4 mb-6"
      style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
      aria-labelledby="signed-in-devices"
    >
      <h2 id="signed-in-devices" tabIndex={-1} className="text-body-sm mb-2" style={{ color: 'var(--color-text-primary)' }}>
        {t('devices.title')}
      </h2>

      {isPending ? (
        <p className="text-body-sm" style={mutedStyle}>
          {t('common.loading')}
        </p>
      ) : isError ? (
        <p className="text-body-sm" style={{ color: 'var(--color-error)' }}>
          {t('devices.unavailable')}
        </p>
      ) : sessions.length === 0 ? (
        <p className="text-body-sm" style={mutedStyle}>
          {t('devices.empty')}
        </p>
      ) : (
        <ul>
          {sessions.map((s) => (
            <li
              key={s.id}
              className="flex flex-wrap items-center justify-between gap-3 py-2"
              style={{ borderTop: '1px solid var(--color-border)' }}
            >
              <div className="min-w-0">
                <p className="text-body-sm break-words" style={{ color: 'var(--color-text-primary)' }}>
                  {deviceName(s)}
                </p>
                <p className="text-caption flex flex-wrap gap-x-3" style={mutedStyle}>
                  <span>{t('devices.signedIn', { date: formatDate(s.created_at) })}</span>
                  <span>{t('devices.lastUsed', { date: formatDate(s.last_seen_at) })}</span>
                  <span>{t('devices.expires', { date: formatDate(s.expires_at) })}</span>
                </p>
              </div>
              {s.current ? (
                <span className="text-body-sm" style={{ color: 'var(--color-success)' }}>
                  {t('devices.current')}
                </span>
              ) : (
                <button
                  type="button"
                  className={buttonClass}
                  style={buttonStyle}
                  aria-label={t('devices.revokeLabel', { device: deviceName(s) })}
                  disabled={revoke.isPending}
                  onClick={(e) => onRevoke(s, e.currentTarget)}
                >
                  {t('devices.revoke')}
                </button>
              )}
            </li>
          ))}
        </ul>
      )}

      {(revoke.isError || signOut.isError) && (
        <p role="alert" className="text-body-sm mt-2" style={{ color: 'var(--color-error)' }}>
          {t('devices.actionFailed')}
        </p>
      )}

      <button
        type="button"
        className={`${buttonClass} mt-3`}
        style={buttonStyle}
        disabled={signOut.isPending}
        onClick={(e) => {
          pressed(e.currentTarget)
          signOut.mutate()
        }}
      >
        {t('devices.signOutHere')}
      </button>
    </section>
  )
}
