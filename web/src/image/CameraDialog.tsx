import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { CameraIndicator } from './CameraIndicator'
import { useCamera } from './useCamera'

const BUTTON = 'inline-flex min-h-11 items-center justify-center rounded-md px-4 text-sm disabled:opacity-50'
const BUTTON_STYLE = { border: '1px solid var(--color-border)', color: 'var(--color-text-primary)' }

interface CameraDialogProps {
  /** Takes the photo the same way as a chosen file. */
  attach: (files: ArrayLike<File>) => void
  /** The dialog is closed; take it away. */
  onClose: () => void
}

/** [F1224-550] Rendered only while open: no dialog, no camera. */
export function CameraDialog({ attach, onClose }: CameraDialogProps) {
  const { t } = useTranslation()
  const titleId = useId()
  const dialogRef = useRef<HTMLDialogElement>(null)
  const videoRef = useRef<HTMLVideoElement>(null)
  const { track, stream, stop } = useCamera()
  const [hasPicture, setHasPicture] = useState(false)
  const [failed, setFailed] = useState(false)
  // [F1224-552] a ref, so that a second press is refused before any redraw
  const takingRef = useRef(false)

  useEffect(() => {
    dialogRef.current?.showModal()
  }, [])

  useEffect(() => {
    if (videoRef.current) videoRef.current.srcObject = stream
  }, [stream])

  // [F1224-553] the camera first, then the dialog; focus goes back after both
  const finish = useCallback(() => {
    stop()
    dialogRef.current?.close()
    onClose()
  }, [stop, onClose])

  // [F1224-552] the frame as it is, as PNG: it is compressed again later
  const capture = () => {
    const video = videoRef.current
    if (video === null || takingRef.current) return
    takingRef.current = true
    setFailed(false)
    const giveUp = () => {
      takingRef.current = false
      setFailed(true)
    }
    const canvas = document.createElement('canvas')
    canvas.width = video.videoWidth
    canvas.height = video.videoHeight
    const context = canvas.getContext('2d')
    if (!context) return giveUp()
    context.drawImage(video, 0, 0, canvas.width, canvas.height)
    canvas.toBlob((blob) => {
      if (blob === null) return giveUp()
      attach([new File([blob], 'photo.png', { type: 'image/png' })])
      finish()
    }, 'image/png')
  }

  return (
    <dialog ref={dialogRef} aria-labelledby={titleId}>
      <div
        className="flex w-[min(90vw,40rem)] flex-col items-start gap-3 rounded-xl p-4"
        style={{ background: 'var(--color-bg-card)', border: '1px solid var(--color-border)' }}
      >
        <h2 id={titleId} className="text-lg" style={{ color: 'var(--color-text-primary)' }}>
          {t('camera.open')}
        </h2>
        <CameraIndicator track={track} />
        <video
          ref={videoRef}
          autoPlay
          muted
          playsInline
          aria-label={t('camera.preview')}
          onLoadedData={(e) => setHasPicture(e.currentTarget.videoWidth > 0)}
          className="max-h-[60vh] w-full"
        />
        {track === null && (
          <p className="text-sm" style={{ color: 'var(--color-text-muted)' }}>
            {t('camera.starting')}
          </p>
        )}
        {failed && (
          <p role="alert" className="text-sm" style={{ color: 'var(--color-error)' }}>
            {t('camera.failed')}
          </p>
        )}
        <button type="button" onClick={capture} disabled={!hasPicture} className={BUTTON} style={BUTTON_STYLE}>
          {t('camera.capture')}
        </button>
      </div>
    </dialog>
  )
}
