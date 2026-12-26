import { useCallback, useEffect, useRef, useState } from 'react'

// `ideal`, so that a laptop without a rear camera still works; no sound, ever
const CONSTRAINTS: MediaStreamConstraints = {
  audio: false,
  video: { facingMode: { ideal: 'environment' }, width: { ideal: 1920 }, height: { ideal: 1080 } },
}

interface Live {
  track: MediaStreamTrack
  stream: MediaStream
}

/** [F1224-550] One camera for as long as the caller is mounted. */
export function useCamera() {
  const [live, setLive] = useState<Live | null>(null)

  const streamRef = useRef<MediaStream | null>(null)

  // stop() fires no `ended`, so the state is cleared as well
  const stop = useCallback(() => {
    streamRef.current?.getTracks().forEach((track) => track.stop())
    streamRef.current = null
    setLive(null)
  }, [])

  useEffect(() => {
    void navigator.mediaDevices.getUserMedia(CONSTRAINTS).then((stream) => {
      streamRef.current = stream
      setLive({ track: stream.getVideoTracks()[0], stream })
    })
  }, [])

  return { track: live?.track ?? null, stream: live?.stream ?? null, stop }
}
