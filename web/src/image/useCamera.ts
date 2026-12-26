import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'

// `ideal`, so that a laptop without a rear camera still works; no sound, ever
const CONSTRAINTS: MediaStreamConstraints = {
  audio: false,
  video: { facingMode: { ideal: 'environment' }, width: { ideal: 1920 }, height: { ideal: 1080 } },
}

interface Live {
  track: MediaStreamTrack
  stream: MediaStream
}

const stopTracks = (stream: MediaStream) => stream.getTracks().forEach((track) => track.stop())

/** Each one is the key of a sentence under `camera.` */
export type CameraError = 'permissionDenied' | 'notFound' | 'failed' | 'ended'

// [F1224-554] by name only: the browser's own words are not shown
function reasonOf(err: unknown): CameraError {
  const name = err instanceof Error || err instanceof DOMException ? err.name : ''
  if (name === 'NotAllowedError' || name === 'SecurityError') return 'permissionDenied'
  return name === 'NotFoundError' ? 'notFound' : 'failed'
}

/**
 * [F1224-550] [F1224-553] One camera for as long as the caller is mounted.
 * Hiding the tab stops it and then calls `onHidden`.
 */
export function useCamera(onHidden: () => void) {
  const [live, setLive] = useState<Live | null>(null)
  const [error, setError] = useState<CameraError | null>(null)
  const releaseRef = useRef<() => void>(() => {})
  const onHiddenRef = useRef(onHidden)
  useLayoutEffect(() => {
    onHiddenRef.current = onHidden
  })

  const stop = useCallback(() => releaseRef.current(), [])

  useEffect(() => {
    // one round per mount, so that StrictMode's first round cannot feed the second
    let over = false
    let stream: MediaStream | null = null
    // [F1224-554] unplugged, or taken back by the system
    const onEnded = () => {
      release()
      setError('ended')
    }
    // stop() fires no `ended`, so the state is cleared as well
    const release = () => {
      over = true
      stream?.getTracks().forEach((track) => track.removeEventListener('ended', onEnded))
      if (stream) stopTracks(stream)
      stream = null
      setLive(null)
    }
    releaseRef.current = release

    void navigator.mediaDevices.getUserMedia(CONSTRAINTS).then(
      (got) => {
        // [F1224-553] closed while the permission was being asked for
        if (over) {
          stopTracks(got)
          return
        }
        stream = got
        const [track] = got.getVideoTracks()
        track.addEventListener('ended', onEnded)
        setLive({ track, stream: got })
      },
      (err: unknown) => {
        if (!over) setError(reasonOf(err))
      },
    )

    const onVisibility = () => {
      if (document.visibilityState !== 'hidden') return
      release()
      onHiddenRef.current()
    }
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      document.removeEventListener('visibilitychange', onVisibility)
      release()
    }
  }, [])

  return { track: live?.track ?? null, stream: live?.stream ?? null, error, stop }
}
