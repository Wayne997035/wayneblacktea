import { describe, expect, it } from 'vitest'
import { act, render, screen } from '@testing-library/react'
import { CameraIndicator } from './CameraIndicator'

class FakeTrack extends EventTarget {
  readyState: MediaStreamTrackState = 'live'
  muted = false
}

const asTrack = (track: FakeTrack) => track as unknown as MediaStreamTrack
const lamp = () => screen.queryByRole('status')

function change(track: FakeTrack, type: string, patch: Partial<Pick<FakeTrack, 'readyState' | 'muted'>>) {
  act(() => {
    Object.assign(track, patch)
    track.dispatchEvent(new Event(type))
  })
}

describe('CameraIndicator', () => {
  // [F1224-551] the lamp reads the track and nothing else
  it('follows the track', () => {
    const track = new FakeTrack()
    const view = render(<CameraIndicator track={asTrack(track)} />)
    expect(lamp()).toHaveTextContent('Camera is on')

    change(track, 'ended', { readyState: 'ended' })
    expect(lamp()).toBeNull()

    view.rerender(<CameraIndicator track={asTrack(new FakeTrack())} />)
    expect(lamp()).not.toBeNull()
    view.rerender(<CameraIndicator track={null} />)
    expect(lamp()).toBeNull()
    view.unmount()

    const ended = new FakeTrack()
    ended.readyState = 'ended'
    render(<CameraIndicator track={asTrack(ended)} />)
    expect(lamp()).toBeNull()
  })

  // [F1224-551] a camera that sends no picture for a moment is still open
  it('stays lit while the picture is paused', () => {
    const track = new FakeTrack()
    const view = render(<CameraIndicator track={asTrack(track)} />)
    change(track, 'mute', { muted: true })
    expect(lamp()).not.toBeNull()
    change(track, 'unmute', { muted: false })
    expect(lamp()).not.toBeNull()
    view.unmount()

    const muted = new FakeTrack()
    muted.muted = true
    render(<CameraIndicator track={asTrack(muted)} />)
    expect(lamp()).toHaveTextContent('Camera is on')
  })
})
