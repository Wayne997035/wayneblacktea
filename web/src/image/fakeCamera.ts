// Test helper: a fake camera, installed on the globals so that pages run their
// own hooks. Install it after installFakeImageBrowser and restore it first: it
// wraps that fake's toBlob.

export class FakeTrack extends EventTarget {
  readyState: MediaStreamTrackState = 'live'
  muted = false
  /** How often stop() was called. */
  stops = 0

  // like the real one, stop() fires no `ended`
  stop() {
    this.stops++
    this.readyState = 'ended'
  }

  /** What the system does to a track: changes it and says so. */
  change(type: 'ended' | 'mute' | 'unmute', patch: Partial<Pick<FakeTrack, 'readyState' | 'muted'>>) {
    Object.assign(this, patch)
    this.dispatchEvent(new Event(type))
  }
}

export interface FakeCamera {
  /** What the next getUserMedia does: give a camera, wait, or fail with this error name. */
  answer: 'grant' | 'hold' | { refuse: string }
  /** The size every <video> reports. */
  width: number
  height: number
  /** Keeps PNG toBlob calls until releasePng. */
  holdPng: boolean
  /** One entry per getUserMedia call. */
  requests: MediaStreamConstraints[]
  /** Every camera handed out, with the stream that carries it. */
  tracks: FakeTrack[]
  streams: MediaStream[]
  /** Grants every request that is being held. */
  grant: () => void
  releasePng: () => void
  /** A browser outside a secure context: no getUserMedia. */
  removeApi: () => void
  restore: () => void
}

/** Puts a property on `target` and returns how to take it off again. */
function install(target: object, name: string, descriptor: PropertyDescriptor): () => void {
  const before = Object.getOwnPropertyDescriptor(target, name)
  Object.defineProperty(target, name, { configurable: true, ...descriptor })
  return () => {
    if (before) Object.defineProperty(target, name, before)
    else Reflect.deleteProperty(target, name)
  }
}

export function installFakeCamera(): FakeCamera {
  const waiting: (() => void)[] = []
  const heldPng: (() => void)[] = []
  const hand = (): MediaStream => {
    const track = new FakeTrack()
    const stream = { getTracks: () => [track], getVideoTracks: () => [track] } as unknown as MediaStream
    fake.tracks.push(track)
    fake.streams.push(stream)
    return stream
  }
  const getUserMedia = (constraints: MediaStreamConstraints) => {
    fake.requests.push(constraints)
    const { answer } = fake
    if (answer === 'grant') return Promise.resolve(hand())
    if (answer === 'hold') return new Promise<MediaStream>((resolve) => waiting.push(() => resolve(hand())))
    return Promise.reject(new DOMException('refused', answer.refuse))
  }

  const toBlob = HTMLCanvasElement.prototype.toBlob
  function heldToBlob(this: HTMLCanvasElement, done: BlobCallback, type?: string, quality?: number) {
    const run = () => toBlob.call(this, done, type, quality)
    if (fake.holdPng && type === 'image/png') heldPng.push(run)
    else run()
  }

  const fake: FakeCamera = {
    answer: 'grant',
    width: 1280,
    height: 720,
    holdPng: false,
    requests: [],
    tracks: [],
    streams: [],
    grant: () => waiting.splice(0).forEach((give) => give()),
    releasePng: () => heldPng.splice(0).forEach((run) => run()),
    removeApi: () => void restores.push(install(navigator, 'mediaDevices', { value: {} })),
    restore: () => restores.splice(0).reverse().forEach((restore) => restore()),
  }
  const restores = [
    install(navigator, 'mediaDevices', { value: { getUserMedia } }),
    install(HTMLVideoElement.prototype, 'videoWidth', { get: () => fake.width }),
    install(HTMLVideoElement.prototype, 'videoHeight', { get: () => fake.height }),
    install(HTMLCanvasElement.prototype, 'toBlob', { writable: true, value: heldToBlob }),
  ]
  return fake
}
