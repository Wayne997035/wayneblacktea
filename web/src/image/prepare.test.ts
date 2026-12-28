import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { installFakeImageBrowser, type FakeImageBrowser } from './fakeImageBrowser'
import { prepareImage } from './prepare'

let browser: FakeImageBrowser

beforeEach(() => {
  browser = installFakeImageBrowser()
})
afterEach(() => browser.restore())

const file = (bytes = 10) => new Blob([new Uint8Array(bytes)])
const calls = (name: string) => browser.calls.filter((c) => c.name === name)
/** (long side, quality) of every attempt. */
const attempts = () => calls('toBlob').map((c) => [Math.max(c.width, c.height), c.quality])
const reason = (bytes?: number) => expect(prepareImage(file(bytes))).rejects

// [F1224-542]
describe('prepareImage', () => {
  it('fits the longest side', async () => {
    for (const [w, h, outW, outH] of [
      [4000, 3000, 1568, 1176],
      [1000, 500, 1000, 500],
      [1, 5000, 1, 1568],
    ]) {
      browser.width = w
      browser.height = h
      browser.calls = []
      const { blob, preview } = await prepareImage(file())
      const [out] = calls('toBlob')
      expect([out.width, out.height, out.type]).toEqual([outW, outH, 'image/jpeg'])
      expect(blob.type).toBe('image/jpeg')
      expect(preview).toMatch(/^data:image\/jpeg/)
    }
  })

  it('paints white first', async () => {
    browser.width = 4000
    browser.height = 3000
    await prepareImage(file())
    const painted = browser.calls.filter((c) => c.name === 'fillRect' || c.name === 'drawImage')
    // the picture that is sent, then the thumbnail
    expect(painted.map((c) => c.name)).toEqual(['fillRect', 'drawImage', 'fillRect', 'drawImage'])
    for (const c of painted) expect(c.rect).toEqual([0, 0, c.width, c.height])
    expect(painted.filter((c) => c.name === 'fillRect').map((c) => c.fillStyle)).toEqual(['#ffffff', '#ffffff'])
    expect(painted.filter((c) => c.name === 'drawImage').map((c) => c.smoothing)).toEqual(['high', 'high'])
    const [thumb] = calls('toDataURL')
    expect([thumb.width, thumb.height, thumb.type, thumb.quality]).toEqual([320, 240, 'image/jpeg', 0.7])
    // the browser's own default turns the picture upright; nothing overrides it
    expect(browser.decodes[0].options).toBeUndefined()
  })

  it('lowers quality, then size', async () => {
    browser.width = 4000
    browser.height = 3000
    browser.blobSizes = [900_001, 900_001, 900_001, 500]
    expect((await prepareImage(file())).blob.size).toBe(500)
    expect(attempts()).toEqual([
      [1568, 0.9],
      [1568, 0.75],
      [1120, 0.75],
      [784, 0.75],
    ])

    browser.calls = []
    browser.blobSizes = [900_000]
    expect((await prepareImage(file())).blob.size).toBe(900_000)
    expect(attempts()).toEqual([[1568, 0.9]])

    browser.calls = []
    browser.blobSizes = [900_001]
    await reason().toMatchObject({ reason: 'tooLarge' })
    expect(attempts()).toHaveLength(4)
  })

  it('refuses what cannot be read', async () => {
    await prepareImage(file(20_000_000))
    expect(browser.decodes).toHaveLength(1)
    expect(browser.closes).toBe(1)

    await reason(20_000_001).toMatchObject({ reason: 'tooLarge' })
    expect(browser.decodes).toHaveLength(1)

    browser.decodeFails = true
    await reason().toMatchObject({ reason: 'unsupported' })

    browser.decodeFails = false
    browser.blobSizes = [null]
    await reason().toMatchObject({ reason: 'unsupported' })
    expect(browser.closes).toBe(2)
  })
})
