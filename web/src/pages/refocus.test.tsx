// [F1224-704] A browser drops the focus of a control that is disabled while its request
// runs. When a slow request fails, the focus goes back to that control.
import type { ReactElement } from 'react'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { QuickAddModal } from '../components/gtd/QuickAddModal'
import { DecisionCreateModal } from '../components/decisions/DecisionCreateModal'
import { VisionPage } from './VisionPage'
import { KnowledgePage } from './KnowledgePage'
import { ReviewsPage } from './ReviewsPage'
import { WorkspacePage } from './WorkspacePage'

const READS: Record<string, unknown> = {
  '/api/workspace/settings': { model_preference: 'claude-sonnet-4-6' },
  '/api/learning/suggestions': { knowledge_items: [], decisions: [] },
  '/api/attention/mutes': { mutes: [] },
}

/** Fails the write request that is waiting. */
let fail: () => Promise<void>

beforeEach(() => {
  vi.stubGlobal(
    'fetch',
    vi.fn((url: string, init?: RequestInit) => {
      if (!init?.method || init.method === 'GET') {
        return Promise.resolve(new Response(JSON.stringify(READS[url] ?? [])))
      }
      return new Promise<Response>((resolve) => {
        fail = async () => {
          await act(async () => resolve(new Response('{"error":"boom"}', { status: 500 })))
        }
      })
    }),
  )
})

afterEach(() => {
  vi.unstubAllGlobals()
})

function show(ui: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>{ui}</MemoryRouter>
    </QueryClientProvider>,
  )
}

// jsdom keeps the focus on a disabled control and ignores blur() on it, so take the
// focus away and remove its holder (as in GoalModal.test.tsx).
function dropFocus() {
  const holder = document.body.appendChild(document.createElement('input'))
  holder.focus()
  holder.remove()
  expect(document.body).toHaveFocus()
}

const button = (name: string) => screen.getByRole('button', { name })

/** Presses the button from the keyboard, the way the focus ends up on it. */
async function press(user: UserEvent, control: HTMLElement) {
  control.focus()
  await user.keyboard('{Enter}')
  return control
}

async function type(user: UserEvent, label: RegExp, text = 'x') {
  await user.type(screen.getByLabelText(label), text)
}

const cases: [string, (user: UserEvent) => Promise<HTMLElement>][] = [
  [
    'add task',
    async (user) => {
      show(<QuickAddModal projects={[]} onClose={() => {}} />)
      await type(user, /Task title/)
      return press(user, button('Add Task'))
    },
  ],
  [
    'log decision',
    async (user) => {
      show(<DecisionCreateModal projects={[]} onClose={() => {}} />)
      for (const label of [/^Title/, /^Context/, /^Decision/, /^Rationale/]) await type(user, label)
      return press(user, button('Log decision'))
    },
  ],
  [
    'new vision item',
    async (user) => {
      show(<VisionPage />)
      await user.click(button('Create new vision item'))
      await type(user, /^Title/)
      await type(user, /^Why Blocked/)
      return press(user, button('Create'))
    },
  ],
  [
    'add knowledge',
    async (user) => {
      show(<KnowledgePage />)
      await user.click(button('Add Entry'))
      // The form takes the focus shortly after it opens; type once it has.
      await waitFor(() => expect(screen.getByLabelText('Type')).toHaveFocus())
      await type(user, /^Title/)
      await type(user, /^Content/)
      return press(user, button('Add'))
    },
  ],
  [
    'add concept',
    async (user) => {
      show(<ReviewsPage />)
      await user.click(screen.getByRole('button', { name: 'Add Concept', expanded: false }))
      await waitFor(() => expect(screen.getByLabelText(/^Title/)).toHaveFocus())
      await type(user, /^Title/)
      await type(user, /^Content/)
      return press(user, button('Add'))
    },
  ],
  [
    'model preference',
    async (user) => {
      show(<WorkspacePage />)
      const select = screen.getByLabelText('Session summary model')
      await user.selectOptions(select, 'claude-haiku-5-5')
      return select
    },
  ],
]

describe('focus after a slow failure', () => {
  // [F1224-704]
  it.each(cases)('a slow failure leaves the focus on the button: %s', async (_name, start) => {
    const control = await start(userEvent.setup())
    await waitFor(() => expect(control).toBeDisabled())
    dropFocus()
    await fail()
    await waitFor(() => expect(control).toBeEnabled())
    expect(control).toHaveFocus()
  })

  // [F1224-704] Control: someone who moved on is left where they are.
  it.each([cases[0], cases[cases.length - 1]])(
    'a slow failure leaves the focus on the button unless it moved: %s',
    async (_name, start) => {
      const control = await start(userEvent.setup())
      await waitFor(() => expect(control).toBeDisabled())
      const elsewhere = document.body.appendChild(document.createElement('input'))
      elsewhere.focus()
      await fail()
      await waitFor(() => expect(control).toBeEnabled())
      expect(elsewhere).toHaveFocus()
      elsewhere.remove()
    },
  )
})
