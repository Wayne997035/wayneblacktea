import { useState } from 'react'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { LoadFailed } from './LoadFailed'

afterEach(async () => {
  await i18next.changeLanguage('en')
})

/** A card whose list could not be read, until Retry is pressed or it comes back alone. */
function Card({ title = 'Goals' }: { title?: string }) {
  const [read, setRead] = useState(false)
  return (
    <section>
      {title && <h2>{title}</h2>}
      {read ? <p>rows</p> : <LoadFailed onRetry={() => setRead(true)} />}
      <span onClick={() => setRead(true)}>comes back alone</span>
    </section>
  )
}

/** Long enough for a focus that was going to move to have moved. */
const settled = () => new Promise((resolve) => setTimeout(resolve, 60))

describe('LoadFailed', () => {
  // [F1224-788]
  it('leaves the focus on the heading of what was read again', async () => {
    render(
      <main>
        <h1>Page</h1>
        <Card />
      </main>,
    )
    screen.getByRole('button', { name: 'Retry' }).focus()
    await userEvent.keyboard('{Enter}')
    expect(screen.getByText('rows')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('heading', { name: 'Goals' })).toHaveFocus())
  })

  // [F1224-788]
  it('does not move the focus out of a dialog, nor when nobody pressed it', async () => {
    const { unmount } = render(
      <main>
        <h1>Page</h1>
        <div role="dialog">
          <Card title="" />
        </div>
      </main>,
    )
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await settled()
    expect(document.body).toHaveFocus()
    unmount()

    render(<Card />)
    await userEvent.click(screen.getByText('comes back alone'))
    await settled()
    expect(screen.getByText('rows')).toBeInTheDocument()
    expect(document.body).toHaveFocus()
  })

  // [F1224-760][F1224-764]
  it.each([
    ['en', 'Failed to load', 'Retry'],
    ['zh-TW', '載入失敗', '重試'],
  ])('says it could not load and tries again', async (lang, message, retry) => {
    await i18next.changeLanguage(lang)
    const onRetry = vi.fn()
    const user = userEvent.setup()
    render(<LoadFailed onRetry={onRetry} />)

    expect(screen.getByRole('alert')).toHaveTextContent(message)
    const button = screen.getByRole('button', { name: retry })
    expect(button).toHaveClass('min-h-11')
    await user.click(button)
    expect(onRetry).toHaveBeenCalledTimes(1)
    // The handler takes no argument: a query's refetch must not be handed the click event.
    expect(onRetry).toHaveBeenCalledWith()
  })
})
