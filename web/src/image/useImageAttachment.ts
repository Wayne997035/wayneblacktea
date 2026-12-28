import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError } from '../lib/api'
import { fetchImageEnabled, uploadImage } from './api'
import { PrepareError, prepareImage } from './prepare'

/** An uploaded image: the server's id and our own thumbnail of it. */
export interface AttachedImage {
  id: string
  preview: string
}

type Slot = { status: 'none' } | { status: 'preparing' } | { status: 'ready'; image: AttachedImage }

/** Each one is the key of a sentence under `image.` */
export type ImageError = 'unsupported' | 'tooLarge' | 'tooFast' | 'unavailable' | 'failed'

// [F1224-545] by status only: the server's words are never read or shown
const UPLOAD_ERRORS: Readonly<Record<number, ImageError>> = {
  413: 'tooLarge',
  415: 'unsupported',
  429: 'tooFast',
  503: 'unavailable',
}

function reasonOf(err: unknown): ImageError {
  if (err instanceof PrepareError) return err.reason
  return (err instanceof ApiError && UPLOAD_ERRORS[err.status]) || 'failed'
}

// The one image waiting to go with the next question.
export function useImageAttachment() {
  // [F1224-540]
  const [available, setAvailable] = useState(false)
  useEffect(() => {
    let gone = false
    void fetchImageEnabled().then((value) => {
      if (!gone) setAvailable(value)
    })
    return () => {
      gone = true
    }
  }, [])

  // the ref is what a send or a late result reads, before the screen is redrawn
  const slotRef = useRef<Slot>({ status: 'none' })
  const [slot, setSlotState] = useState<Slot>({ status: 'none' })
  const [onlyOne, setOnlyOne] = useState(false)
  const [error, setError] = useState<ImageError | null>(null)
  const setSlot = useCallback((next: Slot) => {
    slotRef.current = next
    setSlotState(next)
  }, [])

  // [F1224-543] the upload in flight; aborted by the next image, removal and leaving
  const inFlight = useRef<AbortController | null>(null)
  useEffect(() => () => inFlight.current?.abort(), [])

  // [F1224-541] shrunk and uploaded at once, so that sending does not wait for it
  const attach = useCallback((files: ArrayLike<File>) => {
    if (files.length === 0) return
    const file = files[0]
    inFlight.current?.abort()
    const { signal } = (inFlight.current = new AbortController())
    setSlot({ status: 'preparing' })
    setOnlyOne(files.length > 1)
    setError(null)
    void (async () => {
      try {
        const { blob, preview } = await prepareImage(file)
        if (signal.aborted) return
        const id = await uploadImage(blob, signal)
        // [F1224-543] a late answer for an image no longer wanted
        if (signal.aborted) return
        setSlot({ status: 'ready', image: { id, preview } })
      } catch (err) {
        if (signal.aborted) return
        setSlot({ status: 'none' })
        setError(reasonOf(err))
      }
    })()
  }, [setSlot])

  const remove = useCallback(() => {
    inFlight.current?.abort()
    setSlot({ status: 'none' })
    setOnlyOne(false)
    setError(null)
  }, [setSlot])

  /**
   * [F1224-546] Puts an already uploaded image back. Does nothing once the user
   * has attached another one, uploaded or still on its way.
   */
  const put = useCallback(
    (image: AttachedImage) => {
      if (slotRef.current.status !== 'none') return
      setSlot({ status: 'ready', image })
      // [F1224-675] what was said about a newer image does not apply to this one
      setError(null)
      setOnlyOne(false)
    },
    [setSlot],
  )

  /** [F1224-544] What a send finds right now. */
  const peek = useCallback(() => slotRef.current, [])

  return {
    available,
    preparing: slot.status === 'preparing',
    image: slot.status === 'ready' ? slot.image : null,
    onlyOne,
    error,
    attach,
    remove,
    put,
    peek,
  }
}

export type ImageAttachmentState = ReturnType<typeof useImageAttachment>
