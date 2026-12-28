// Test helper: fake image decoder and canvas, installed on the globals so that
// pages run the real prepareImage (jsdom draws nothing).

export interface CanvasCall {
  name: 'fillRect' | 'drawImage' | 'toBlob' | 'toDataURL'
  /** Size of the canvas at the time of the call. */
  width: number
  height: number
  /** fillRect and drawImage: the numbers passed. */
  rect?: number[]
  fillStyle?: string
  smoothing?: string
  type?: string
  quality?: number
}

export interface FakeImageBrowser {
  /** Size of the next decoded picture. */
  width: number
  height: number
  decodeFails: boolean
  /** Byte size per toBlob call, the last one repeats; null: no blob. */
  blobSizes: (number | null)[]
  calls: CanvasCall[]
  /** One entry per createImageBitmap call. */
  decodes: { file: Blob; options: unknown }[]
  closes: number
  restore: () => void
}

/** Puts `value` on `target` and returns how to take it off again. */
function install(target: object, name: string, value: unknown): () => void {
  const before = Object.getOwnPropertyDescriptor(target, name)
  Object.defineProperty(target, name, { configurable: true, writable: true, value })
  return () => {
    if (before) Object.defineProperty(target, name, before)
    else Reflect.deleteProperty(target, name)
  }
}

interface FakeContext {
  fillStyle: string
  imageSmoothingQuality: string
  fillRect: (...rect: number[]) => void
  drawImage: (source: unknown, ...rect: number[]) => void
}

export function installFakeImageBrowser(): FakeImageBrowser {
  const contexts = new WeakMap<HTMLCanvasElement, FakeContext>()
  let previews = 0
  const fake: FakeImageBrowser = {
    width: 800,
    height: 600,
    decodeFails: false,
    blobSizes: [1000],
    calls: [],
    decodes: [],
    closes: 0,
    restore: () => restores.forEach((restore) => restore()),
  }
  const size = (canvas: HTMLCanvasElement) => ({ width: canvas.width, height: canvas.height })
  const toBlobs = () => fake.calls.filter((c) => c.name === 'toBlob').length

  const createImageBitmap = (file: Blob, options?: unknown) => {
    fake.decodes.push({ file, options })
    if (fake.decodeFails) return Promise.reject(new DOMException('cannot decode', 'InvalidStateError'))
    return Promise.resolve({ width: fake.width, height: fake.height, close: () => void fake.closes++ })
  }

  function getContext(this: HTMLCanvasElement) {
    const existing = contexts.get(this)
    if (existing) return existing
    const made: FakeContext = {
      fillStyle: '#000000',
      imageSmoothingQuality: 'low',
      fillRect: (...rect) =>
        void fake.calls.push({ name: 'fillRect', ...size(this), rect, fillStyle: made.fillStyle }),
      drawImage: (_source, ...rect) =>
        void fake.calls.push({ name: 'drawImage', ...size(this), rect, smoothing: made.imageSmoothingQuality }),
    }
    contexts.set(this, made)
    return made
  }

  function toBlob(this: HTMLCanvasElement, done: (blob: Blob | null) => void, type?: string, quality?: number) {
    const bytes = fake.blobSizes[Math.min(toBlobs(), fake.blobSizes.length - 1)]
    fake.calls.push({ name: 'toBlob', ...size(this), type, quality })
    queueMicrotask(() => done(bytes === null ? null : new Blob([new Uint8Array(bytes)], { type })))
  }

  function toDataURL(this: HTMLCanvasElement, type?: string, quality?: number) {
    fake.calls.push({ name: 'toDataURL', ...size(this), type, quality })
    return `data:image/jpeg;base64,preview${++previews}`
  }

  const restores = [
    install(globalThis, 'createImageBitmap', createImageBitmap),
    install(HTMLCanvasElement.prototype, 'getContext', getContext),
    install(HTMLCanvasElement.prototype, 'toBlob', toBlob),
    install(HTMLCanvasElement.prototype, 'toDataURL', toDataURL),
    // so that a page using it shows a blob: source a test can reject
    install(URL, 'createObjectURL', () => 'blob:fake'),
  ]
  return fake
}
