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
    expect(next).toBeDisabled()
    for (const button of [previous, next]) expect(button).toHaveClass('min-h-11', 'min-w-11')
    fireEvent.click(previous)
    expect(second.props.onSelect).toHaveBeenCalledWith(1)
    second.unmount()

    const first = footer({ offerRetry: false, selected: 1, total: 2 })
    expect(screen.getByRole('button', { name: en.presence.reanswer.previous })).toBeDisabled()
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
})
