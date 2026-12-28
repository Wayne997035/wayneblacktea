// [F1224-704] A browser drops the focus of a control that is disabled while its request
// runs. When a slow request fails, the focus goes back to that control; when one succeeds
// and takes the control with it, to the heading of its section. [F1224-783]
import type { ReactElement } from 'react'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent, { type UserEvent } from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { QuickAddModal } from '../components/gtd/QuickAddModal'
import { DecisionCreateModal } from '../components/decisions/DecisionCreateModal'
import { PersonaSettings } from '../components/persona/PersonaSettings'
import { NoticeSettings } from '../components/workspace/NoticeSettings'
import { SignedInDevices } from '../components/workspace/SignedInDevices'
import { VisionPage } from './VisionPage'
import { KnowledgePage } from './KnowledgePage'
import { ReviewsPage } from './ReviewsPage'
import { WorkspacePage } from './WorkspacePage'

const AT = '2026-12-01T04:00:00Z'
const PERSONA = { directness: 0.3, humor: 0.1, initiative: 0.2, challenge_level: 0.4, verbosity: 'detailed', context_mode: 'exploration' }
const DEVICE = { id: 'd2', user_agent: 'other', created_at: AT, last_seen_at: AT, expires_at: AT, current: false }
const INITIAL: Record<string, unknown> = {
  '/api/workspace/settings': { model_preference: 'claude-sonnet-4-6' },
  '/api/learning/suggestions': { knowledge_items: [], decisions: [] },
  '/api/attention/mutes': { mutes: [{ key: 'kind:due', until: null, created_at: AT }] },
  '/api/sessions': [DEVICE],
  '/api/control/persona': PERSONA,
}
let READS = INITIAL

/** Fails the write request that is waiting. */
let fail: () => Promise<void>
/** Lets it succeed; from then on the reads answer with after. */
let succeed: (after: Record<string, unknown>, body?: unknown) => Promise<void>

beforeEach(() => {
  READS = INITIAL
  vi.stubGlobal('confirm', () => true)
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
        succeed = async (after, body) => {
          READS = { ...INITIAL, ...after }
          await act(async () => resolve(body ? new Response(JSON.stringify(body)) : new Response(null, { status: 204 })))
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

// [F1224-783]
const reopen = async (user: UserEvent) => {
  show(<NoticeSettings />)
  return press(user, await screen.findByRole('button', { name: /^Turn back on/ }))
}
const signOutDevice = async (user: UserEvent) => {
  show(<SignedInDevices />)
  return press(user, await screen.findByRole('button', { name: /^Sign out (other|Unknown)/ }))
}
const switchReminders = async (user: UserEvent) => {
  show(<NoticeSettings />)
  const box = await screen.findByRole('checkbox')
  box.focus()
  await user.keyboard(' ')
  return box
}
const signOutHere = async (user: UserEvent) => {
  show(<SignedInDevices />)
  return press(user, button('Sign out on this device'))
}
const savePersona = async (user: UserEvent) => {
  show(<PersonaSettings />)
  const save = await screen.findByRole('button', { name: 'Save' })
  await waitFor(() => expect(save).toBeEnabled())
  return press(user, save)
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
  ['reopen a reminder', reopen],
  ['switch the reminders', switchReminders],
  ['sign out a device', signOutDevice],
  ['sign out here', signOutHere],
  ['save the persona', savePersona],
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
    await waitFor(() => expect(control).toHaveFocus())
  })

  // [F1224-783]
  it.each<[string, typeof reopen, Record<string, unknown>, string]>([
    ['a reminder turned back on', reopen, { '/api/attention/mutes': { mutes: [] } }, 'Reminders'],
    ['a device signed out', signOutDevice, { '/api/sessions': [] }, 'Signed-in devices'],
  ])('a success that takes the button away leaves the focus on the heading: %s', async (_name, start, after, heading) => {
    const control = await start(userEvent.setup())
    await waitFor(() => expect(control).toBeDisabled())
    dropFocus()
    await succeed(after)
    await waitFor(() => expect(screen.getByRole('heading', { name: heading })).toHaveFocus())
    expect(control).not.toBeInTheDocument()
  })

  // [F1224-783]
  it('a saved persona leaves the focus on the button', async () => {
    const control = await savePersona(userEvent.setup())
    await waitFor(() => expect(control).toBeDisabled())
    dropFocus()
    await succeed({}, PERSONA)
    await waitFor(() => expect(control).toHaveFocus())
  })

  // [F1224-704][F1224-783] Control: someone who moved on is left where they are.
  it.each(cases)(
    'a slow failure leaves the focus on the button unless it moved: %s',
    async (_name, start) => {
      const control = await start(userEvent.setup())
      await waitFor(() => expect(control).toBeDisabled())
      const elsewhere = document.body.appendChild(document.createElement('input'))
      elsewhere.focus()
      await fail()
      await waitFor(() => expect(control).toBeEnabled())
      await new Promise((resolve) => setTimeout(resolve, 60)) // the focus moves a frame later
      expect(elsewhere).toHaveFocus()
      elsewhere.remove()
    },
  )
})
