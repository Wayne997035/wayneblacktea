import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Copy } from 'lucide-react'
import type { Perception } from '../types/presence'

// What was seen in the image of one answer. Every server string, and above all a
// code's content (anyone can print a QR code), is a React text node only: a URL
// is never made into a link.

// [F1224-585] formats with a name of their own
const KNOWN_FORMATS: ReadonlySet<string> = new Set(['qr_code', 'ean_13', 'upc_a', 'code_128', 'code_39'])
/** [F1224-586] The server cuts a longer value to this many characters and adds "…". */
const MAX_VALUE_RUNES = 1000

const mutedStyle = { color: 'var(--color-text-muted)' }
const buttonStyle = { color: 'var(--color-accent-blue)', border: '1px solid var(--color-border)' }

type CopyState = 'idle' | 'copied' | 'copyFailed'

interface PerceptionDetailsProps {
  perception: Perception
}

export function PerceptionDetails({ perception }: PerceptionDetailsProps) {
  const { t } = useTranslation()
  const [copyState, setCopyState] = useState<CopyState>('idle')
  const { codes, text, entities, uncertainty } = perception
  // [F1224-586] only there on a secure connection
  const canCopy = Boolean(navigator.clipboard)

  const copy = async (value: string) => {
    setCopyState('idle') // so that a second press is announced again
    try {
      await navigator.clipboard.writeText(value)
      setCopyState('copied')
    } catch {
      setCopyState('copyFailed')
    }
  }

  return (
    <div className="mt-2 flex flex-col gap-2 whitespace-normal">
      {/* [F1224-585] */}
      {codes.length > 0 && (
        <div className="flex flex-col gap-2">
          <p className="font-semibold">{t('perception.codesTitle')}</p>
          <ul className="flex flex-col gap-2">
            {codes.map((code, index) => {
              const format = t(`perception.format.${KNOWN_FORMATS.has(code.format) ? code.format : 'other'}`)
              const truncated = code.value.endsWith('…') && Array.from(code.value).length > MAX_VALUE_RUNES
              return (
                <li key={index}>
                  <div className="flex items-start gap-2">
                    <div className="min-w-0 flex-1">
                      <span className="block text-xs" style={mutedStyle}>
                        {format}
                      </span>
                      <code className="block select-text whitespace-pre-wrap break-all font-mono">{code.value}</code>
                    </div>
                    {/* [F1224-586] [F1224-589] */}
                    {canCopy && (
                      <button
                        type="button"
                        aria-label={t('perception.copy', { format })}
                        onClick={() => void copy(code.value)}
                        className="flex h-11 w-11 shrink-0 items-center justify-center rounded-md"
                        style={buttonStyle}
                      >
                        <Copy size={16} aria-hidden="true" />
                      </button>
                    )}
                  </div>
                  {truncated && (
                    <p className="text-xs" style={{ color: 'var(--color-warning)' }}>
                      {t('perception.truncated')}
                    </p>
                  )}
                </li>
              )
            })}
          </ul>
          <p role="status" className="text-xs" style={mutedStyle}>
            {copyState !== 'idle' && t(`perception.${copyState}`)}
          </p>
          <p className="text-xs" style={mutedStyle}>
            {t('perception.check')}
          </p>
        </div>
      )}
      {/* [F1224-587] */}
      {(text.length > 0 || entities.length > 0 || uncertainty.length > 0) && (
        <details>
          {/* [F1224-589] tabIndex: user-event leaves a bare summary out of the tab order */}
          <summary tabIndex={0} className="min-h-11 cursor-pointer py-3" style={{ color: 'var(--color-accent-blue)' }}>
            {t('perception.details')}
          </summary>
          <div className="flex flex-col gap-2">
            {text.length > 0 && (
              <div>
                <p className="text-xs" style={mutedStyle}>
                  {t('perception.text')}
                </p>
                <ul>
                  {text.map((line, index) => (
                    <li key={index}>
                      <span>{line}</span>
                    </li>
                  ))}
                </ul>
              </div>
            )}
            {entities.length > 0 && (
              <div>
                <p className="text-xs" style={mutedStyle}>
                  {t('perception.entities')}
                </p>
                <ul>
                  {entities.map((entity, index) => (
                    <li key={index}>
                      <span>{entity.name}</span>{' '}
                      <span className="text-xs" style={mutedStyle}>
                        {t(`perception.basis.${entity.basis}`)}
                      </span>
                    </li>
                  ))}
                </ul>
              </div>
            )}
            {uncertainty.length > 0 && (
              <div>
                <p className="text-xs" style={mutedStyle}>
                  {t('perception.uncertainty')}
                </p>
                <ul>
                  {uncertainty.map((line, index) => (
                    <li key={index}>
                      <span>{line}</span>
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        </details>
      )}
    </div>
  )
}
