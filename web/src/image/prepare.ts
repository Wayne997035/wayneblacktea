// [F1224-542] Turns whatever the user picked into a small upright JPEG before it
// leaves the page. The file name and its claimed type are not looked at: what the
// browser can decode is an image.

export type PrepareReason = 'unsupported' | 'tooLarge'

export class PrepareError extends Error {
  readonly reason: PrepareReason

  constructor(reason: PrepareReason) {
    super(reason)
    this.name = 'PrepareError'
    this.reason = reason
  }
}

export interface PreparedImage {
  /** What gets uploaded. */
  blob: Blob
  /** A data: URL of the thumbnail; the page's CSP allows no blob: images. */
  preview: string
}

const MAX_FILE_BYTES = 20_000_000
/** Under the server's 1,000,000, with room for browsers that encode differently. */
const MAX_OUTPUT_BYTES = 900_000
/** (long side, JPEG quality), tried in this order. */
const ATTEMPTS = [
  [1568, 0.9],
  [1568, 0.75],
  [1120, 0.75],
  [784, 0.75],
] as const
const PREVIEW_SIDE = 320
const PREVIEW_QUALITY = 0.7

/** The picture on a white canvas, its long side at most `side`; never enlarged. */
function draw(bitmap: ImageBitmap, side: number): HTMLCanvasElement {
  const scale = Math.min(1, side / Math.max(bitmap.width, bitmap.height))
  const canvas = document.createElement('canvas')
  canvas.width = Math.max(1, Math.round(bitmap.width * scale))
  canvas.height = Math.max(1, Math.round(bitmap.height * scale))
  const context = canvas.getContext('2d')
  if (!context) throw new PrepareError('unsupported')
  context.imageSmoothingQuality = 'high'
  // JPEG has no transparency
  context.fillStyle = '#ffffff'
  context.fillRect(0, 0, canvas.width, canvas.height)
  context.drawImage(bitmap, 0, 0, canvas.width, canvas.height)
  return canvas
}

const toJpeg = (canvas: HTMLCanvasElement, quality: number) =>
  new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, 'image/jpeg', quality))

export async function prepareImage(file: Blob): Promise<PreparedImage> {
  if (file.size > MAX_FILE_BYTES) throw new PrepareError('tooLarge')
  let bitmap: ImageBitmap
  try {
    // no options: the default follows the orientation tag of the file
    bitmap = await createImageBitmap(file)
  } catch {
    throw new PrepareError('unsupported')
  }
  try {
    for (const [side, quality] of ATTEMPTS) {
      const blob = await toJpeg(draw(bitmap, side), quality)
      if (blob === null) throw new PrepareError('unsupported')
      if (blob.size <= MAX_OUTPUT_BYTES) {
        return { blob, preview: draw(bitmap, PREVIEW_SIDE).toDataURL('image/jpeg', PREVIEW_QUALITY) }
      }
    }
    throw new PrepareError('tooLarge')
  } finally {
    bitmap.close()
  }
}
