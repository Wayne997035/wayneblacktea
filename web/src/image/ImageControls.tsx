import { ImagePlus } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import type { ImageAttachmentState } from './useImageAttachment'

interface ImageRowProps {
  images: ImageAttachmentState
  /** The line is not open. */
  disabled: boolean
}

// [F1224-540] The row above the message box. A server that cannot read images
// gets no row at all.
export function ImageRow({ images, disabled }: ImageRowProps) {
  const { t } = useTranslation()
  if (!images.available) return null
  return (
    <div className="flex flex-wrap items-center gap-2">
      <button
        type="button"
        disabled={disabled}
        aria-label={t('image.attach')}
        className="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-md disabled:opacity-50"
        style={{ border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }}
      >
        <ImagePlus aria-hidden="true" size={20} />
      </button>
    </div>
  )
}
