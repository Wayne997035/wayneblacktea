import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18next from 'i18next'
import { PersonaSettings } from './PersonaSettings'
import en from '../../i18n/en.json'
import zhTW from '../../i18n/zh-TW.json'
import type { Persona } from '../../types/api'

// No value here is a default, and neither select value is its first option.
const stored: Persona = {
  directness: 0.333,
  humor: 0.111,
  verbosity: 'detailed',
  initiative: 0.222,
  challenge_level: 0.444,
  context_mode: 'exploration',
}
const RANGES = ['directness', 'humor', 'initiative', 'challenge_level'] as const

let server: Persona
let getStatus: number
let putStatus: number
let hold: Promise<void> | null
let bodies: unknown[]

async function fakeFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const method = init?.method ?? 'GET'
  if (String(input) !== '/api/control/persona') throw new Error(`unexpected ${String(input)}`)
  if (method === 'PUT') {
    const body = JSON.parse(String(init?.body)) as Persona
    bodies.push(body)
    if (hold) await hold
    if (putStatus !== 200) return new Response('{"error":"SERVER TEXT"}', { status: putStatus })
    server = body
    return new Response(JSON.stringify(server), { status: 200 })
  }
  if (getStatus !== 200) return new Response('{"error":"SERVER TEXT"}', { status: getStatus })
  return new Response(JSON.stringify(server), { status: 200 })
}

const newClient = () =>
  new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false, staleTime: 30_000 } } })

function renderPersona(client = newClient()) {
  return render(
    <QueryClientProvider client={client}>
      <PersonaSettings />
    </QueryClientProvider>,
  )
}

const slider = (name: string) => screen.getByRole('slider', { name }) as HTMLInputElement
const verbosity = () => screen.getByRole('combobox', { name: en.persona.verbosityLabel }) as HTMLSelectElement
const mode = () => screen.getByRole('combobox', { name: en.persona.contextModeLabel }) as HTMLSelectElement
const saveButton = () => screen.getByRole('button', { name: en.persona.save })
const querySave = () => screen.queryByRole('button', { name: en.persona.save })
const loaded = () => screen.findByRole('button', { name: en.persona.save })

beforeEach(() => {
  server = { ...stored }
  getStatus = 200
  putStatus = 200
  hold = null
  bodies = []
  vi.stubGlobal('fetch', vi.fn(fakeFetch))
})

afterEach(async () => {
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

// [F1224-380] what is on screen is what the server holds, or it says it cannot read it.
describe('PersonaSettings reading', () => {
  it('shows every stored value unrounded', async () => {
    renderPersona()
    await loaded()
    for (const field of RANGES) {
      const input = slider(en.persona[field])
      expect(input.value).toBe(String(stored[field]))
      expect(input.parentElement?.textContent).toBe(`${en.persona[field]}${stored[field]}`)
    }
    expect(verbosity().value).toBe('detailed')
    expect(mode().value).toBe('exploration')
  })

  it('says it is loading and offers nothing to save', () => {
    vi.mocked(fetch).mockImplementation(() => new Promise<Response>(() => {}))
    renderPersona()
    expect(screen.getByRole('status')).toHaveTextContent(en.common.loading)
    expect(querySave()).toBeNull()
    expect(screen.queryByRole('slider')).toBeNull()
  })

  it('says it cannot read the settings instead of showing defaults', async () => {
    getStatus = 500
    renderPersona()
    expect(await screen.findByRole('alert')).toHaveTextContent(en.persona.loadFailed)
    expect(querySave()).toBeNull()
    expect(screen.queryByRole('slider')).toBeNull()
    expect(screen.queryByRole('combobox')).toBeNull()
    expect(screen.queryByText(/SERVER TEXT/)).toBeNull()
  })

  it('drops cached values when reading them again fails', async () => {
    const client = newClient()
    client.setQueryData(['control', 'persona'], stored)
    getStatus = 500
    renderPersona(client)
    expect(await screen.findByRole('alert')).toHaveTextContent(en.persona.loadFailed)
    expect(querySave()).toBeNull()
  })

  it('cannot be saved while cached values are being read again', () => {
    const client = newClient()
    client.setQueryData(['control', 'persona'], stored)
    vi.mocked(fetch).mockImplementation(() => new Promise<Response>(() => {}))
    renderPersona(client)
    expect(saveButton()).toBeDisabled()
  })
})

// [F1224-381] all six fields go out; untouched ones exactly as they were read.
describe('PersonaSettings saving', () => {
  it('sends the stored numbers, not the ones a browser snapped onto the step', async () => {
    renderPersona()
    await loaded()
    fireEvent.change(slider(en.persona.humor), { target: { value: '0.6' } })
    // jsdom does not snap a range to its step; do what a browser does, without events.
    const snapped = { directness: '0.35', initiative: '0.2', challenge_level: '0.45' } as const
    for (const [field, value] of Object.entries(snapped)) {
      slider(en.persona[field as keyof typeof snapped]).value = value
    }
    fireEvent.click(saveButton())
    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0]).toStrictEqual({ ...stored, humor: 0.6 })
  })

  it('sends changed choices with the other four as read', async () => {
    renderPersona()
    await loaded()
    fireEvent.change(verbosity(), { target: { value: 'minimal' } })
    fireEvent.change(mode(), { target: { value: 'incident' } })
    fireEvent.click(saveButton())
    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0]).toStrictEqual({ ...stored, verbosity: 'minimal', context_mode: 'incident' })
  })

  it('uses a step of 0.05 from 0 to 1', async () => {
    renderPersona()
    await loaded()
    for (const field of RANGES) {
      const input = slider(en.persona[field])
      expect([input.min, input.max, input.step]).toEqual(['0', '1', '0.05'])
    }
  })

  it('locks the form while saving, then says saved until something changes', async () => {
    let release: () => void = () => {}
    hold = new Promise((resolve) => (release = resolve))
    renderPersona()
    await loaded()
    fireEvent.change(slider(en.persona.humor), { target: { value: '0.6' } })
    fireEvent.click(saveButton())
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent(en.persona.saving))
    expect(saveButton()).toBeDisabled()
    expect(slider(en.persona.humor)).toBeDisabled()
    fireEvent.click(saveButton())

    release()
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent(en.persona.saved))
    expect(bodies).toHaveLength(1)
    expect(saveButton()).toBeEnabled()
    expect(slider(en.persona.humor).value).toBe('0.6')

    fireEvent.change(slider(en.persona.humor), { target: { value: '0.7' } })
    await waitFor(() => expect(screen.queryByRole('status')).toBeNull())
  })

  it('keeps the changes and says so when the save is refused', async () => {
    putStatus = 400
    renderPersona()
    await loaded()
    fireEvent.change(slider(en.persona.humor), { target: { value: '0.6' } })
    fireEvent.change(verbosity(), { target: { value: 'minimal' } })
    fireEvent.click(saveButton())
    expect(await screen.findByRole('alert')).toHaveTextContent(en.persona.saveFailed)
    expect(slider(en.persona.humor).value).toBe('0.6')
    expect(verbosity().value).toBe('minimal')
    expect(screen.queryByText(/SERVER TEXT/)).toBeNull()
    expect(screen.queryByRole('status')).toBeNull()

    putStatus = 200
    fireEvent.click(saveButton())
    await waitFor(() => expect(bodies).toHaveLength(2))
    expect(bodies[1]).toStrictEqual({ ...stored, humor: 0.6, verbosity: 'minimal' })
  })
})

// [F1224-383] the four fixed rules are stated and nothing looks like it could turn them off.
describe('PersonaSettings fixed rules', () => {
  it('states the rules while loading, when loaded and when the read fails', async () => {
    const view = renderPersona()
    expect(screen.getByText(en.persona.fixedRules)).toBeInTheDocument()
    await loaded()
    expect(screen.getByText(en.persona.fixedRules)).toBeInTheDocument()
    view.unmount()

    getStatus = 500
    renderPersona()
    await screen.findByRole('alert')
    expect(screen.getByText(en.persona.fixedRules)).toBeInTheDocument()
  })

  it('explains the override only while incident mode is selected', async () => {
    renderPersona()
    await loaded()
    expect(screen.queryByText(en.persona.incidentNote)).toBeNull()
    fireEvent.change(mode(), { target: { value: 'incident' } })
    expect(screen.getByText(en.persona.incidentNote)).toBeInTheDocument()
    fireEvent.change(mode(), { target: { value: 'execution' } })
    expect(screen.queryByText(en.persona.incidentNote)).toBeNull()
  })

  it('has exactly six settings and one save button', async () => {
    const { container } = renderPersona()
    await loaded()
    const interactive = container.querySelectorAll(
      'input, select, textarea, button, a, summary, [tabindex], [contenteditable], [role="switch"], [role="checkbox"]',
    )
    expect(interactive).toHaveLength(7)
    expect(screen.getAllByRole('slider')).toHaveLength(4)
    expect(screen.getAllByRole('combobox')).toHaveLength(2)
    expect(screen.getAllByRole('button')).toHaveLength(1)
  })

  it('names every control and option in the interface language', async () => {
    await i18next.changeLanguage('zh-TW')
    server = { ...stored, context_mode: 'incident' }
    renderPersona()
    await screen.findByRole('button', { name: zhTW.persona.save })
    expect(screen.getByRole('heading', { name: zhTW.persona.title })).toBeInTheDocument()
    for (const field of RANGES) expect(slider(zhTW.persona[field])).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: zhTW.persona.verbosityLabel })).toHaveTextContent('精簡自動詳細')
    expect(screen.getByRole('combobox', { name: zhTW.persona.contextModeLabel })).toHaveTextContent('事故探索執行')
    expect(screen.getByText(zhTW.persona.fixedRules)).toBeInTheDocument()
    expect(screen.getByText(zhTW.persona.incidentNote)).toBeInTheDocument()
  })
})
