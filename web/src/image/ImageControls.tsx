import { useCallback, useRef, useState } from 'react'
import { Camera, ImagePlus, X } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { CameraDialog } from './CameraDialog'
import type { ImageAttachmentState } from './useImageAttachment'

interface ImageRowProps {
  images: ImageAttachmentState
  /** The line is not open. */
  disabled: boolean
}

// [F1224-550] The camera button and, only while open, its dialog. Outside a
// secure context there is no getUserMedia, and then there is no button.
function CameraButton({ disabled, attach }: { disabled: boolean; attach: ImageAttachmentState['attach'] }) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const buttonRef = useRef<HTMLButtonElement>(null)
  // [F1224-553] by now the dialog is closed, so the button can take focus
  const close = useCallback(() => {
    setOpen(false)
    buttonRef.current?.focus()
  }, [])
  if (navigator.mediaDevices?.getUserMedia === undefined) return null
  return (
    <>
      <button
        ref={buttonRef}
        type="button"
        onClick={() => setOpen(true)}
        disabled={disabled}
        aria-label={t('camera.open')}
        className="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-md disabled:opacity-50"
        style={{ border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }}
      >
        <Camera aria-hidden="true" size={20} />
      </button>
      {open && <CameraDialog attach={attach} onClose={close} />}
    </>
  )
}

// [F1224-540] The row above the message box. A server that cannot read images
// gets no row at all.
export function ImageRow({ images, disabled }: ImageRowProps) {
  const { t } = useTranslation()
  const inputRef = useRef<HTMLInputElement>(null)
  const buttonRef = useRef<HTMLButtonElement>(null)
  if (!images.available) return null
  return (
    <div className="flex flex-wrap items-center gap-2">
      {/* [F1224-541] */}
      <button
        ref={buttonRef}
        type="button"
        onClick={() => inputRef.current?.click()}
        disabled={disabled}
        aria-label={t('image.attach')}
        className="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-md disabled:opacity-50"
        style={{ border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }}
      >
        <ImagePlus aria-hidden="true" size={20} />
      </button>
      {/* no `capture`: with it a phone offers no old photos */}
      <input
        ref={inputRef}
        type="file"
        accept="image/*"
        hidden
        onChange={(e) => {
          // taken out first: clearing the field empties its list
          const files = Array.from(e.target.files ?? [])
          // so that the same file can be chosen again
          e.target.value = ''
          images.attach(files)
        }}
      />
      <CameraButton disabled={disabled} attach={images.attach} />
      {/* [F1224-543] */}
      {images.image !== null && (
        <>
          <img src={images.image.preview} alt={t('image.previewAlt')} className="max-h-24 max-w-full rounded-md" />
          <button
            type="button"
            onClick={() => {
              images.remove()
              // this button goes away with the image
              buttonRef.current?.focus()
            }}
            aria-label={t('image.remove')}
            className="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-md"
            style={{ border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }}
          >
            <X aria-hidden="true" size={20} />
          </button>
        </>
      )}
      {/* [F1224-549] always there, so that a change in it is read out */}
      <p role="status" className="text-sm" style={{ color: 'var(--color-text-muted)' }}>
        {images.preparing && <span>{t('image.preparing')} </span>}
        {images.image !== null && <span>{t('image.ready')} </span>}
        {images.onlyOne && <span>{t('image.onlyOne')}</span>}
      </p>
      {/* [F1224-545] */}
      {images.error !== null && (
        <p role="alert" className="text-sm" style={{ color: 'var(--color-error)' }}>
          {t(`image.${images.error}`)}
        </p>
      )}
    </div>
  )
}
