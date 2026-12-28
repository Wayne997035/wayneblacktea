import { useEffect, useState, type ReactNode } from 'react'
import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import i18next from 'i18next'
import { LoadFailed } from './LoadFailed'

afterEach(async () => {
  await i18next.changeLanguage('en')
})

/**
 * A card that could not be read. Tried again it shows that it loads, then its rows in
 * another element, as the cards of the start page do. With own, the failure has a
 * section to itself that goes with it.
 */
function Card({ own = false }: { own?: boolean }) {
  const [state, setState] = useState<'failed' | 'loading' | 'read'>('failed')
  useEffect(() => {
    if (state !== 'loading') return
    const timer = setTimeout(() => setState('read'), 60)
    return () => clearTimeout(timer)
  }, [state])

  if (state === 'read') return <article>rows</article>
  if (state === 'loading') return <div>loading</div>
  const failed = <LoadFailed onRetry={() => setState('loading')} />
  if (!own) return <div>{failed}</div>
  return (
    <section>
      <h3>Goes with it</h3>
      {failed}
    </section>
  )
}

/** Long enough for a focus that was going to move to have moved. */
const settled = () => new Promise((resolve) => setTimeout(resolve, 60))

describe('LoadFailed', () => {
  // [F1224-788][F1224-792]
  it.each([
    [
      'the title of its section',
      <main>
        <h1>Page</h1>
        <section>
          <h2 data-testid="place">Goals</h2>
          <Card />
        </section>
      </main>,
    ],
    [
      'its section when that has no title, not on the title next door',
      <main>
        <h1>Page</h1>
        <div>
          <section data-testid="place">
            <Card />
          </section>
          <section>
            <h3>An old decision</h3>
          </section>
        </div>
      </main>,
    ],
    [
      'the title of the page',
      <main>
        <h1 data-testid="place">Page</h1>
        <Card />
      </main>,
    ],
    [
      'the page when that has no title',
      <main data-testid="place">
        <section>
          <h2>Another</h2>
        </section>
        <Card />
      </main>,
    ],
    [
      'what is around a section that went with it',
      <main>
        <h1>Page</h1>
        <section data-testid="place">
          <Card own />
        </section>
      </main>,
    ],
    [
      'the dialog, not on the page behind it',
      <main>
        <h1>Page</h1>
        <div role="dialog" data-testid="place">
          <Card />
        </div>
      </main>,
    ],
  ])('leaves the focus on %s', async (_name, page) => {
    render(page)
    screen.getByRole('button', { name: 'Retry' }).focus()
    await userEvent.keyboard('{Enter}')
    expect(await screen.findByText('rows')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByTestId('place')).toHaveFocus())
  })

  // [F1224-788]
  it('leaves the focus alone when nobody pressed it', async () => {
    const page = (list: ReactNode) => (
      <main>
        <h1>Page</h1>
        {list}
      </main>
    )
    const { rerender } = render(page(<LoadFailed onRetry={() => {}} />))
    rerender(page(<p>rows</p>))
    await settled()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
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
