import { useEffect, useState } from 'react'
import { fetchImageEnabled } from './api'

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

  return { available }
}

export type ImageAttachmentState = ReturnType<typeof useImageAttachment>
