import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useAuthStore } from '../stores/authStore'
import { fetchVoiceEnabled, transcribe } from './api'

const fetchMock = vi.fn<typeof fetch>()
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

beforeEach(() => {
  fetchMock.mockReset()
  vi.stubGlobal('fetch', fetchMock)
})

afterEach(() => vi.unstubAllGlobals())

describe('voice api', () => {
  // [F1224-466]
  it('enabled defaults to off', async () => {
    for (const reply of [
      () => Promise.resolve(json({ enabled: false })),
      () => Promise.resolve(json({})),
      () => Promise.resolve(json(null)),
      () => Promise.resolve(json({ enabled: 'true' })),
      () => Promise.resolve(json({ enabled: true }, 500)),
      () => Promise.resolve(json({}, 404)),
      () => Promise.resolve(new Response('<html>', { status: 200 })),
      () => Promise.reject(new TypeError('offline')),
    ]) {
      fetchMock.mockImplementationOnce(reply)
      expect(await fetchVoiceEnabled()).toBe(false)
    }
    fetchMock.mockResolvedValueOnce(json({ enabled: true }))
    expect(await fetchVoiceEnabled()).toBe(true)
    expect(fetchMock.mock.calls[0][0]).toBe('/api/voice')
  })

  // [F1224-471] the raw audio goes out under its own type, with the language
  it('posts the audio with its own content type', async () => {
    fetchMock.mockResolvedValueOnce(json({ text: '今天進度' }))
    const blob = new Blob(['audio'], { type: 'audio/webm;codecs=opus' })

    expect(await transcribe(blob, 'zh')).toBe('今天進度')

    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('/api/voice/transcriptions?lang=zh')
    expect(init?.method).toBe('POST')
    expect(init?.body).toBe(blob)
    expect(init?.credentials).toBe('include')
    expect(init?.headers).toEqual({ 'Content-Type': 'audio/webm;codecs=opus' })
  })

  // [F1224-471]
  it('rejects a failed or malformed transcription, and a 401 shows the login page', async () => {
    const blob = new Blob(['audio'], { type: 'audio/mp4' })
    fetchMock.mockResolvedValueOnce(json({ error: 'transcription_failed' }, 502))
    await expect(transcribe(blob, 'en')).rejects.toThrow()
    fetchMock.mockResolvedValueOnce(json({}))
    await expect(transcribe(blob, 'en')).rejects.toThrow()

    useAuthStore.getState().setStatus('authenticated')
    fetchMock.mockResolvedValueOnce(json({}, 401))
    await expect(transcribe(blob, 'en')).rejects.toThrow()
    expect(useAuthStore.getState().status).toBe('unauthenticated')
  })
})
