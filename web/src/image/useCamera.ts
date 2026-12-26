import { useEffect, useState } from 'react'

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

  useEffect(() => {
    void navigator.mediaDevices.getUserMedia(CONSTRAINTS).then((stream) => {
      setLive({ track: stream.getVideoTracks()[0], stream })
    })
  }, [])

  return { track: live?.track ?? null, stream: live?.stream ?? null }
}
