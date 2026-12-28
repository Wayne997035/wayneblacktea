// [F1224-162] The vision page is fully translated.
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, act, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import i18next from 'i18next'
import { VisionPage } from './VisionPage'
import { useToastStore } from '../stores/toastStore'

const item = {
  id: 'v1',
  title: '整理工作流程',
  why_blocked: '還沒有時間處理',
  depends_on: [],
  parent_initiative: '第二季改善',
  status: 'open',
  created_at: '2026-03-05T12:00:00Z',
}

let listFails = false

beforeEach(async () => {
  listFails = false
  vi.stubGlobal(
    'fetch',
    vi.fn((_url: string, init?: RequestInit) => {
      // The create request never answers, so the submitting state stays up.
      if (init?.method === 'POST') return new Promise(() => {})
      if (listFails) return Promise.resolve(new Response('boom', { status: 500 }))
      return Promise.resolve(new Response(JSON.stringify([item]), { status: 200 }))
    }),
  )
  await i18next.changeLanguage('zh-TW')
})

afterEach(async () => {
  vi.unstubAllGlobals()
  await i18next.changeLanguage('en')
})

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <VisionPage />
    </QueryClientProvider>,
  )
}

/** Visible text, aria-labels and placeholders must hold no English word. */
function expectNoEnglish() {
  const strings = [document.body.textContent ?? '']
  for (const el of document.body.querySelectorAll('[aria-label], [placeholder]')) {
    strings.push(el.getAttribute('aria-label') ?? '', el.getAttribute('placeholder') ?? '')
  }
  expect(strings.filter((s) => /[A-Za-z]{2,}/.test(s))).toEqual([])
}

describe('VisionPage', () => {
  // [F1224-162]
  it('renders fully translated', async () => {
    const user = userEvent.setup()
    renderPage()
    await screen.findByText('整理工作流程')
    expect(screen.getByRole('heading', { name: '願景' })).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: '開放中' })).toBeInTheDocument()
    expectNoEnglish()

    await user.click(screen.getByRole('button', { name: '建立新的願景項目' }))
    await user.click(screen.getByRole('button', { name: '建立' }))
    expect(screen.getAllByRole('alert')).toHaveLength(2)
    expectNoEnglish()

    await user.type(screen.getByLabelText(/標題/), '新的方向')
    await user.type(screen.getByLabelText(/卡住原因/), '等待決定')
    await user.click(screen.getByRole('button', { name: '建立' }))
    expect(await screen.findByRole('button', { name: '建立中…' })).toBeDisabled()
    expectNoEnglish()
  })

  // [F1224-162]
  it('renders fully translated when the list fails to load', async () => {
    listFails = true
    renderPage()
    expect(await screen.findByRole('alert')).toHaveTextContent('願景項目載入失敗')
    expectNoEnglish()
  })

  // [F1224-702]
  it('the new vision dialog behaves like the others', async () => {
    let answer: (res: Response) => void = () => {}
    vi.stubGlobal(
      'fetch',
      vi.fn((_url: string, init?: RequestInit) => {
        if (init?.method === 'POST') {
          return new Promise<Response>((resolve) => {
            answer = resolve
          })
        }
        return Promise.resolve(new Response(JSON.stringify([item]), { status: 200 }))
      }),
    )
    // A show() stand-in too, so that using it fails on the showModal assertion below.
    const proto: { show?: () => void } = HTMLDialogElement.prototype
    const hadShow = 'show' in proto
    proto.show ??= function show(this: HTMLDialogElement) {
      this.setAttribute('open', '')
    }
    const showModal = vi.spyOn(HTMLDialogElement.prototype, 'showModal')
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const user = userEvent.setup()
    renderPage()
    await screen.findByText('整理工作流程')
    const add = screen.getByRole('button', { name: '建立新的願景項目' })
    const dialog = () => screen.getByRole<HTMLDialogElement>('dialog')
    const gone = () => {
      expect(screen.queryByRole('dialog')).toBeNull()
      expect(add).toHaveFocus()
    }
    const cancelKey = () => {
      const e = new Event('cancel', { cancelable: true })
      act(() => {
        dialog().dispatchEvent(e)
      })
      return e
    }

    await user.click(add)
    expect(dialog().tagName).toBe('DIALOG')
    expect(dialog()).toHaveAttribute('open')
    expect(showModal).toHaveBeenCalled()
    expect(dialog()).toHaveAccessibleName('新增願景項目')
    // Escape on an untouched form: the browser's default closes it.
    expect(cancelKey().defaultPrevented).toBe(false)
    expect(confirm).not.toHaveBeenCalled()
    act(() => dialog().close())
    gone()

    await user.click(add)
    await user.click(dialog()) // the backdrop
    gone()

    await user.click(add)
    await user.click(screen.getByRole('button', { name: '取消' }))
    gone()

    await user.click(add)
    await user.type(screen.getByLabelText(/標題/), '新的方向')
    expect(cancelKey().defaultPrevented).toBe(true)
    expect(confirm).toHaveBeenLastCalledWith('確定要捨棄修改？')
    expect(dialog()).toHaveAttribute('open')
    await user.click(dialog())
    expect(dialog()).toHaveAttribute('open')
    confirm.mockReturnValue(true)
    cancelKey()
    gone()

    // A failed save stays in the dialog and never shows the server's words.
    useToastStore.setState({ toasts: [] })
    await user.click(add)
    await user.type(screen.getByLabelText(/標題/), '新的方向')
    await user.type(screen.getByLabelText(/卡住原因/), '等待決定')
    await user.click(screen.getByRole('button', { name: '建立' }))
    await act(async () => answer(new Response('zz-server-words', { status: 500 })))
    expect(await screen.findByRole('alert')).toHaveTextContent('儲存失敗，請重試。')
    expect(dialog()).toHaveAttribute('open')
    const { toasts } = useToastStore.getState()
    const toast = toasts[toasts.length - 1]
    expect(toast?.message).toBe(i18next.t('vision.createFailed'))
    expect(toast?.message).not.toContain('zz-server-words')

    await user.click(screen.getByRole('button', { name: '建立' }))
    await act(async () => answer(new Response('{}', { status: 201 })))
    await waitFor(gone)

    if (!hadShow) delete proto.show
    showModal.mockRestore()
    confirm.mockRestore()
  })

  // [F1224-702] The server's own words stay off the screen here too.
  it('a failed status change is said in local words', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn((_url: string, init?: RequestInit) =>
        Promise.resolve(
          init?.method === 'PATCH'
            ? new Response('zz-server-words', { status: 500 })
            : new Response(JSON.stringify([item]), { status: 200 }),
        ),
      ),
    )
    useToastStore.setState({ toasts: [] })
    renderPage()
    const status = await screen.findByRole('combobox')
    await userEvent.setup().selectOptions(status, 'discussing')
    await waitFor(() =>
      expect(useToastStore.getState().toasts.map(({ message }) => message)).toEqual(['無法更新願景項目']),
    )
  })

  // [F1224-163]
  it('switching language re-renders dates', async () => {
    renderPage()
    expect(await screen.findByText('3月5日')).toBeInTheDocument()

    await act(async () => {
      await i18next.changeLanguage('en')
    })
    expect(screen.getByText('Mar 5')).toBeInTheDocument()
  })
})

// [F1224-753]
describe('VisionPage failed read', () => {
  it('a failed read is not an empty list', async () => {
    listFails = true
    renderPage()

    expect(await screen.findByRole('alert')).toHaveTextContent(i18next.t('vision.loadFailed'))
    expect(screen.queryByText(i18next.t('vision.empty'))).toBeNull()
  })
})

// jsdom keeps the focus on a disabled control, so take it away and remove its holder
// (as in refocus.test.tsx).
function dropFocus() {
  const holder = document.body.appendChild(document.createElement('input'))
  holder.focus()
  holder.remove()
  expect(document.body).toHaveFocus()
}

/** Lets the frame in which the focus is moved go by. */
const settle = () => act(() => new Promise<void>((done) => setTimeout(done, 80)))

// [F1224-754]
describe('VisionPage focus', () => {
  let answer: (status: number) => Promise<void>

  beforeEach(async () => {
    await i18next.changeLanguage('en')
    let list = [item]
    vi.stubGlobal(
      'fetch',
      vi.fn((url: string, init?: RequestInit) => {
        const method = init?.method ?? 'GET'
        if (method === 'GET') {
          const wanted = new URL(url, 'http://x').searchParams.get('status')
          return Promise.resolve(new Response(JSON.stringify(list.filter((v) => !wanted || v.status === wanted))))
        }
        return new Promise<Response>((resolve) => {
          answer = async (status) => {
            if (status < 400 && method === 'PATCH') list = [{ ...item, status: JSON.parse(String(init?.body)).status }]
            await act(async () => resolve(new Response('{}', { status })))
          }
        })
      }),
    )
  })

  const heading = () => screen.getByRole('heading', { level: 1 })

  async function changeStatus() {
    const select = await screen.findByRole('combobox')
    await userEvent.setup().selectOptions(select, 'discussing')
    await waitFor(() => expect(select).toBeDisabled())
    dropFocus()
    return select
  }

  it('changing a status keeps the focus', async () => {
    renderPage()
    const select = await changeStatus()
    await answer(200)

    await waitFor(() => expect(select).toHaveValue('discussing'))
    await waitFor(() => expect(select).toHaveFocus())
  })

  it('changing a status keeps the focus: after a failure', async () => {
    renderPage()
    const select = await changeStatus()
    await answer(500)

    await waitFor(() => expect(select).toHaveFocus())
  })

  it('changing a status keeps the focus: the heading when the card leaves the tab', async () => {
    renderPage()
    await userEvent.setup().click(screen.getByRole('tab', { name: 'Open' }))
    await changeStatus()
    await answer(200)

    await waitFor(() => expect(screen.queryByRole('combobox')).toBeNull())
    await waitFor(() => expect(heading()).toHaveFocus())
  })

  it('changing a status keeps the focus: not when the reader has moved on', async () => {
    renderPage()
    const select = await screen.findByRole('combobox')
    await userEvent.setup().selectOptions(select, 'discussing')
    const elsewhere = screen.getByRole('tab', { name: 'Open' })
    elsewhere.focus()
    await answer(200)
    await settle()

    expect(elsewhere).toHaveFocus()
  })

  const newButton = () => screen.getByRole('button', { name: 'Create new vision item' })

  it('the form hands the focus back', async () => {
    renderPage()
    const user = userEvent.setup()
    await screen.findByRole('combobox')
    await user.click(newButton())
    await user.type(screen.getByLabelText(/^Title/), 'x')
    await user.type(screen.getByLabelText(/^Why Blocked/), 'y')
    await user.click(screen.getByRole('button', { name: 'Create' }))
    dropFocus()
    await answer(201)

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(newButton()).toHaveFocus())
  })

  it('the form hands the focus back: after cancel', async () => {
    renderPage()
    const user = userEvent.setup()
    await screen.findByRole('combobox')
    await user.click(newButton())
    await user.click(screen.getByRole('button', { name: 'Cancel' }))

    await waitFor(() => expect(newButton()).toHaveFocus())
  })
})
