import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import type { ComponentProps } from 'react'
import { ReplyFooter } from './ReplyFooter'
import en from '../i18n/en.json'

type Props = ComponentProps<typeof ReplyFooter>

function footer(over: Partial<Props> = {}) {
  const props: Props = {
    model: 'claude-haiku-5-5',
    offerRetry: true,
    retryDisabled: false,
    asking: false,
    selected: 1,
    total: 1,
    notice: null,
    onRetry: vi.fn(),
    onSelect: vi.fn(),
    ...over,
  }
  return { props, ...render(<ReplyFooter {...props} />) }
}

const retryBtn = () => screen.queryByRole('button', { name: en.presence.reanswer.button })

describe('ReplyFooter', () => {
  // [F1224-360]
  it('shows the retry button only when allowed', () => {
    const first = footer()
    expect(screen.getByText('Haiku')).toBeInTheDocument()
    expect(retryBtn()).toBeEnabled()
    fireEvent.click(retryBtn()!)
    expect(first.props.onRetry).toHaveBeenCalledTimes(1)
    first.unmount()

    footer({ offerRetry: false })
    expect(screen.getByText('Haiku')).toBeInTheDocument()
    expect(retryBtn()).toBeNull()
  })

  // [F1224-360]
  it.each([
    ['claude-haiku-5-5', 'Haiku'],
    ['claude-sonnet-5-6', 'Sonnet'],
    ['meta-llama/llama-4-scout', 'llama-4-scout'],
    ['gpt-oss-120b', 'gpt-oss-120b'],
  ])('names the model %s as %s', (model, shown) => {
    footer({ model, offerRetry: false })
    expect(screen.getByText(shown)).toBeInTheDocument()
  })

  // [F1224-360] an old server sends none of the new fields
  it('renders nothing without a model, a button, versions or a line', () => {
    const { container } = footer({ model: '', offerRetry: false })
    expect(container).toBeEmptyDOMElement()
  })

  // [F1224-362]
  it('switches versions with named buttons of touch size', () => {
    const second = footer({ offerRetry: false, selected: 2, total: 2 })
    const previous = screen.getByRole('button', { name: en.presence.reanswer.previous })
    const next = screen.getByRole('button', { name: en.presence.reanswer.next })
    expect(screen.getByText('2 / 2')).toBeInTheDocument()
    // [F1224-744] at its end a button keeps the focus, so it is not `disabled`
    expect(next).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(next)
    expect(second.props.onSelect).not.toHaveBeenCalled()
    for (const button of [previous, next]) expect(button).toHaveClass('min-h-11', 'min-w-11')
    fireEvent.click(previous)
    expect(second.props.onSelect).toHaveBeenCalledWith(1)
    second.unmount()

    const first = footer({ offerRetry: false, selected: 1, total: 2 })
    const atStart = screen.getByRole('button', { name: en.presence.reanswer.previous })
    expect(atStart).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(atStart)
    expect(first.props.onSelect).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: en.presence.reanswer.next }))
    expect(first.props.onSelect).toHaveBeenCalledWith(2)
  })

  // [F1224-361] [F1224-363]
  it('announces the running and failed lines as status', () => {
    const asking = footer({ asking: true, retryDisabled: true })
    expect(screen.getByRole('status')).toHaveTextContent(en.presence.reanswer.asking)
    expect(retryBtn()).toBeDisabled()
    expect(retryBtn()).toHaveClass('min-h-11', 'min-w-11')
    asking.unmount()

    footer({ notice: 'refused' })
    expect(screen.getByRole('status')).toHaveTextContent(en.presence.reanswer.refused)
  })

  const versionBtn = (name: 'previous' | 'next') => screen.getByRole('button', { name: en.presence.reanswer[name] })

  // [F1224-744]
  it('the last version keeps the focus', () => {
    const view = footer({ offerRetry: false, selected: 2, total: 2 })
    const previous = versionBtn('previous')
    previous.focus()
    fireEvent.click(previous)
    view.rerender(<ReplyFooter {...view.props} selected={1} />)
    expect(document.activeElement).toBe(previous)
    expect(previous).not.toHaveAttribute('disabled')
    expect(previous).toHaveAttribute('aria-disabled', 'true')
    vi.mocked(view.props.onSelect).mockClear()
    fireEvent.click(previous)
    expect(view.props.onSelect).not.toHaveBeenCalled()
    expect(versionBtn('next')).not.toHaveAttribute('aria-disabled')
  })

  /** What a browser does when the focused button is disabled; jsdom does not. */
  const dropFocus = () => {
    const passing = document.createElement('button')
    document.body.append(passing)
    passing.focus()
    passing.remove()
  }

  /** Presses the re-answer button and shows the footer while the answer is on its way. */
  function askAgain() {
    const view = footer()
    retryBtn()!.focus()
    fireEvent.click(retryBtn()!)
    dropFocus()
    view.rerender(<ReplyFooter {...view.props} asking retryDisabled />)
    expect(document.activeElement).toBe(document.body)
    return view
  }

  // [F1224-744]
  it('a finished re-answer hands the focus on', () => {
    const succeeded = askAgain()
    succeeded.rerender(<ReplyFooter {...succeeded.props} offerRetry={false} selected={2} total={2} />)
    expect(document.activeElement).toBe(versionBtn('previous'))
    succeeded.unmount()

    const failed = askAgain()
    failed.rerender(<ReplyFooter {...failed.props} notice="failed" />)
    expect(document.activeElement).toBe(retryBtn())
    failed.unmount()

    // the user has moved on meanwhile
    const field = document.createElement('input')
    document.body.append(field)
    const elsewhere = askAgain()
    field.focus()
    elsewhere.rerender(<ReplyFooter {...elsewhere.props} notice="failed" />)
    expect(document.activeElement).toBe(field)
    field.remove()
  })
})
