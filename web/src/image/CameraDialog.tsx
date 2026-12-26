import { useEffect, useId, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import { CameraIndicator } from './CameraIndicator'
import { useCamera } from './useCamera'

/** [F1224-550] Rendered only while open: no dialog, no camera. */
export function CameraDialog() {
  const { t } = useTranslation()
  const titleId = useId()
  const dialogRef = useRef<HTMLDialogElement>(null)
  const videoRef = useRef<HTMLVideoElement>(null)
  const { track, stream } = useCamera()

  useEffect(() => {
    dialogRef.current?.showModal()
  }, [])

  useEffect(() => {
    if (videoRef.current) videoRef.current.srcObject = stream
  }, [stream])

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
        <video ref={videoRef} autoPlay muted playsInline className="max-h-[60vh] w-full" />
      </div>
    </dialog>
  )
}
