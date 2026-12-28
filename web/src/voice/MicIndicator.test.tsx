import { describe, expect, it, vi } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { MicIndicator } from './MicIndicator'
import { useVoiceCapture, type VoiceBrowser } from './useVoiceCapture'

vi.mock('./api', () => ({ fetchVoiceEnabled: () => Promise.resolve(true), transcribe: vi.fn() }))

class FakeTrack extends EventTarget {
  readyState: MediaStreamTrackState = 'live'
  muted = false
  stop() {
    this.readyState = 'ended'
  }
}

const asTrack = (track: FakeTrack) => track as unknown as MediaStreamTrack
const lamp = () => screen.queryByRole('status')

function change(track: FakeTrack, type: string, patch: Partial<Pick<FakeTrack, 'readyState' | 'muted'>>) {
  act(() => {
    Object.assign(track, patch)
    track.dispatchEvent(new Event(type))
  })
}

/** A browser whose microphone is the given track, with a recorder that records nothing. */
function browserWith(track: FakeTrack): VoiceBrowser {
  const stream = { getTracks: () => [track], getAudioTracks: () => [track] }
  return {
    mediaDevices: { getUserMedia: () => Promise.resolve(stream) },
    MediaRecorder: class {
      static isTypeSupported = () => true
      start() {}
      stop() {}
    },
    AudioContext: class {
      resume = () => Promise.resolve()
      close = () => Promise.resolve()
      createMediaStreamSource = () => ({ connect: () => {} })
      createAnalyser = () => ({ fftSize: 32, getFloatTimeDomainData: () => {} })
    },
  } as unknown as VoiceBrowser
}

function Capture({ browser }: { browser: VoiceBrowser }) {
  const voice = useVoiceCapture({
    lang: 'en',
    channelOpen: true,
    onText: () => {},
    onSpeechStart: () => {},
    browser,
  })
  return (
    <>
      <button onClick={voice.listening ? voice.stop : voice.start}>toggle</button>
      <MicIndicator track={voice.track} />
    </>
  )
}

describe('MicIndicator', () => {
  // [F1224-467] lit after start; dark, with the track stopped, after the second press
  it('follows the track', async () => {
    const track = new FakeTrack()
    const view = render(<Capture browser={browserWith(track)} />)
    const press = () => act(async () => screen.getByRole('button').click())
    await act(async () => {})
    expect(lamp()).toBeNull()

    await press()
    expect(lamp()).toHaveTextContent('Microphone is on')
    expect(track.readyState).toBe('live')

    await press()
    expect(track.readyState).toBe('ended')
    expect(lamp()).toBeNull()
    view.unmount()
  })

  // [F1224-467]
  it('external stop', () => {
    const track = new FakeTrack()
    render(<MicIndicator track={asTrack(track)} />)
    expect(lamp()).toHaveTextContent('Microphone is on')

    change(track, 'mute', { muted: true })
    expect(lamp()).toBeNull()
    change(track, 'unmute', { muted: false })
    expect(lamp()).not.toBeNull()
    change(track, 'ended', { readyState: 'ended' })
    expect(lamp()).toBeNull()
  })

  // [F1224-467]
  it('is not rendered without a live, unmuted track', () => {
    const muted = new FakeTrack()
    muted.muted = true
    const ended = new FakeTrack()
    ended.stop()
    for (const track of [null, asTrack(muted), asTrack(ended)]) {
      const view = render(<MicIndicator track={track} />)
      expect(lamp()).toBeNull()
      view.unmount()
    }
  })

  // [F1224-467] a change between render and subscription must not be lost
  it('reads the track again when it subscribes', () => {
    const track = new FakeTrack()
    const subscribe = track.addEventListener.bind(track)
    track.addEventListener = (type: string, listener: EventListenerOrEventListenerObject | null) => {
      track.muted = true
      subscribe(type, listener)
    }
    render(<MicIndicator track={asTrack(track)} />)
    expect(lamp()).toBeNull()
  })
})
