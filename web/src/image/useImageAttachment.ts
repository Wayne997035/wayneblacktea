import { useCallback, useEffect, useRef, useState } from 'react'
import { fetchImageEnabled, uploadImage } from './api'
import { prepareImage } from './prepare'

/** An uploaded image: the server's id and our own thumbnail of it. */
export interface AttachedImage {
  id: string
  preview: string
}

type Slot = { status: 'none' } | { status: 'preparing' } | { status: 'ready'; image: AttachedImage }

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
  const setSlot = useCallback((next: Slot) => {
    slotRef.current = next
    setSlotState(next)
  }, [])

  // [F1224-541] shrunk and uploaded at once, so that sending does not wait for it
  const attach = useCallback((files: ArrayLike<File>) => {
    if (files.length === 0) return
    const file = files[0]
    setSlot({ status: 'preparing' })
    setOnlyOne(files.length > 1)
    void (async () => {
      const { blob, preview } = await prepareImage(file)
      const id = await uploadImage(blob, new AbortController().signal)
      setSlot({ status: 'ready', image: { id, preview } })
    })()
  }, [setSlot])

  const remove = useCallback(() => {
    setSlot({ status: 'none' })
    setOnlyOne(false)
  }, [setSlot])

  /** [F1224-544] What a send finds right now. */
  const peek = useCallback(() => slotRef.current, [])

  return {
    available,
    preparing: slot.status === 'preparing',
    image: slot.status === 'ready' ? slot.image : null,
    onlyOne,
    attach,
    remove,
    peek,
  }
}

export type ImageAttachmentState = ReturnType<typeof useImageAttachment>
